import { afterEach, describe, expect, it, vi } from 'vitest'
import type { PasskeyCreationOptionsJSON } from '../src/api/types'
import { groupSecret, passkeyProblemText, totpLoginFailure } from '../src/domain/mfa'
import { ApiError } from '../src/api/client'
import {
  base64urlDecode,
  base64urlEncode,
  createPasskey,
  creationOptions,
  getPasskey,
  guessPasskeyName,
  PasskeyError,
  passkeysSupported,
} from '../src/domain/webauthn'

afterEach(() => {
  vi.unstubAllGlobals()
})

const bytes = (...values: number[]) => new Uint8Array(values)
const text = (s: string) => new TextEncoder().encode(s)

function creation(): PasskeyCreationOptionsJSON {
  return {
    challenge: base64urlEncode(bytes(1, 2, 3, 250, 251, 252)),
    rp: { id: 'backup.example.com', name: 'homelab-backup' },
    user: { id: base64urlEncode(bytes(9, 8, 7)), name: 'admin', displayName: 'homelab-backup 管理員' },
    pubKeyCredParams: [{ type: 'public-key', alg: -7 }, { type: 'public-key', alg: -257 }],
    timeout: 120000,
    attestation: 'none',
    excludeCredentials: [{ type: 'public-key', id: base64urlEncode(bytes(0xff, 0xfe)) }],
    authenticatorSelection: { residentKey: 'required', userVerification: 'required' },
  }
}

function attestation(publicKey: ArrayBuffer | null) {
  return {
    rawId: bytes(0xfb, 0xff, 0x01).buffer,
    response: {
      clientDataJSON: text('{"type":"webauthn.create"}').buffer,
      getAuthenticatorData: () => bytes(5, 6).buffer,
      getPublicKey: () => publicKey,
      getPublicKeyAlgorithm: () => -7,
    },
  }
}

describe('base64url', () => {
  it('encodes without padding using - and _ and decodes back', () => {
    expect(base64urlEncode(bytes(0xfb, 0xff))).toBe('-_8')
    expect(base64urlEncode(bytes(0xfb, 0xff).buffer)).toBe('-_8')
    expect([...base64urlDecode('-_8')]).toEqual([0xfb, 0xff])
    expect([...base64urlDecode('-_8=')]).toEqual([0xfb, 0xff])
    const all = new Uint8Array(256).map((_, i) => i)
    expect([...base64urlDecode(base64urlEncode(all))]).toEqual([...all])
    // a 32-byte token, as the server issues challenges, survives the round trip unchanged
    const token = 'q83vEjRWeJCrze8SNFZ4kKvN7xI0VniQq83vEjRWeJA'
    expect(base64urlEncode(base64urlDecode(token))).toBe(token)
    expect(base64urlEncode(bytes(1, 2, 3, 4, 5).subarray(1, 3))).toBe(base64urlEncode(bytes(2, 3)))
  })

  it('rejects malformed input with a PasskeyError', () => {
    expect(() => base64urlDecode('*not base64*')).toThrow(PasskeyError)
  })
})

describe('passkeysSupported', () => {
  it('needs PublicKeyCredential and navigator.credentials', () => {
    vi.stubGlobal('PublicKeyCredential', undefined)
    expect(passkeysSupported()).toBe(false)
    vi.stubGlobal('PublicKeyCredential', function PublicKeyCredential() {})
    vi.stubGlobal('navigator', { credentials: undefined })
    expect(passkeysSupported()).toBe(false)
    vi.stubGlobal('navigator', { credentials: {} })
    expect(passkeysSupported()).toBe(true)
  })
})

describe('createPasskey', () => {
  it('turns the base64url options into bytes and the attestation into the request body', async () => {
    const options = creation()
    const converted = creationOptions(options)
    expect([...(converted.challenge as Uint8Array)]).toEqual([1, 2, 3, 250, 251, 252])
    expect([...(converted.user.id as Uint8Array)]).toEqual([9, 8, 7])
    expect([...(converted.excludeCredentials![0]!.id as Uint8Array)]).toEqual([0xff, 0xfe])
    expect(converted.rp).toEqual({ id: 'backup.example.com', name: 'homelab-backup' })
    expect(converted.authenticatorSelection).toMatchObject({ residentKey: 'required', requireResidentKey: true, userVerification: 'required' })

    const create = vi.fn(async () => attestation(bytes(0x30, 0x59).buffer) as unknown as Credential)
    const body = await createPasskey(options, { create, get: vi.fn() })
    expect(create).toHaveBeenCalledOnce()
    expect(body).toEqual({
      challenge: options.challenge,
      id: '-_8B',
      client_data_json: base64urlEncode(text('{"type":"webauthn.create"}')),
      authenticator_data: 'BQY',
      public_key: 'MFk',
      public_key_algorithm: -7,
    })
  })

  it('explains a missing public key (old browser or unsupported algorithm)', async () => {
    const create = vi.fn(async () => attestation(null) as unknown as Credential)
    await expect(createPasskey(creation(), { create, get: vi.fn() })).rejects.toThrow(/版本太舊|不支援的演算法/)
  })

  it('maps a cancelled or timed-out ceremony to a friendly, quiet error', async () => {
    const create = vi.fn(async () => {
      throw new DOMException('The operation either timed out or was not allowed.', 'NotAllowedError')
    })
    const error = await createPasskey(creation(), { create, get: vi.fn() }).catch((e: unknown) => e)
    expect(error).toBeInstanceOf(PasskeyError)
    expect((error as PasskeyError).cancelled).toBe(true)
    expect((error as PasskeyError).message).toContain('已取消')

    const exists = vi.fn(async () => {
      throw new DOMException('excluded', 'InvalidStateError')
    })
    await expect(createPasskey(creation(), { create: exists, get: vi.fn() })).rejects.toThrow('已經有這個網站的 passkey')
  })
})

describe('getPasskey', () => {
  it('returns the sign-in body for POST /api/login/passkey', async () => {
    const challenge = base64urlEncode(bytes(4, 5, 6))
    const get = vi.fn(async (options?: CredentialRequestOptions) => {
      expect([...(options!.publicKey!.challenge as Uint8Array)]).toEqual([4, 5, 6])
      expect(options!.publicKey!.rpId).toBe('localhost')
      expect(options!.publicKey!.userVerification).toBe('required')
      return {
        rawId: bytes(1, 2).buffer,
        response: { clientDataJSON: bytes(3).buffer, authenticatorData: bytes(4).buffer, signature: bytes(0xfb).buffer },
      } as unknown as Credential
    })
    const body = await getPasskey({ challenge, rpId: 'localhost', timeout: 120000, userVerification: 'required' }, { create: vi.fn(), get })
    expect(body).toEqual({ challenge, id: 'AQI', client_data_json: 'Aw', authenticator_data: 'BA', signature: '-w' })
  })

  it('treats a null credential as cancelled', async () => {
    const get = vi.fn(async () => null)
    await expect(
      getPasskey({ challenge: 'AA', rpId: 'localhost', timeout: 1, userVerification: 'required' }, { create: vi.fn(), get }),
    ).rejects.toMatchObject({ cancelled: true })
  })
})

describe('mfa helpers', () => {
  it('groups the secret in fours, names passkeys, and explains address problems', () => {
    expect(groupSecret('JBSWY3DPEHPK3PXPJBSWY3DPEHPK3PXP')).toBe('JBSW Y3DP EHPK 3PXP JBSW Y3DP EHPK 3PXP')
    expect(groupSecret('ABCDEF')).toBe('ABCD EF')
    expect(guessPasskeyName('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15')).toBe('Safari / macOS')
    expect(guessPasskeyName('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0 Safari/537.36 Edg/130.0')).toBe('Edge / Windows')
    expect(guessPasskeyName('')).toBe('Passkey')
    expect(passkeyProblemText('ip-address', '8686')).toContain('http://localhost:8686')
    expect(passkeyProblemText('insecure', '')).toContain('HTTPS')
    expect(passkeyProblemText('', '')).toBe('')
  })

  it('tells a wrong code from an expired sign-in', () => {
    expect(totpLoginFailure(new ApiError(401, 'wrong code'))).toMatchObject({ backToPassword: false })
    expect(totpLoginFailure(new ApiError(401, 'the sign-in has expired; enter the password again'))).toMatchObject({ backToPassword: true })
    expect(totpLoginFailure(new ApiError(429, 'too many', 42)).message).toContain('42 秒')
  })
})
