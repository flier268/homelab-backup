// Passkeys (WebAuthn) in the browser: the server speaks JSON with
// base64url strings (no padding); navigator.credentials wants bytes.

import type {
  PasskeyCreationOptionsJSON,
  PasskeyLoginBody,
  PasskeyRegistrationBody,
  PasskeyRequestOptionsJSON,
} from '../api/types'

/** A passkey ceremony that failed, with a message for the user. */
export class PasskeyError extends Error {
  constructor(
    message: string,
    /** The user cancelled or the browser timed out (nothing to report loudly). */
    readonly cancelled = false,
  ) {
    super(message)
    this.name = 'PasskeyError'
  }
}

export function base64urlEncode(data: ArrayBuffer | ArrayBufferView): string {
  const bytes = data instanceof ArrayBuffer ? new Uint8Array(data) : new Uint8Array(data.buffer, data.byteOffset, data.byteLength)
  let binary = ''
  for (const b of bytes) binary += String.fromCharCode(b)
  return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '')
}

export function base64urlDecode(value: string): Uint8Array<ArrayBuffer> {
  const base64 = value.replace(/=+$/, '').replace(/-/g, '+').replace(/_/g, '/')
  let binary: string
  try {
    binary = atob(base64 + '='.repeat((4 - (base64.length % 4)) % 4))
  } catch {
    throw new PasskeyError('伺服器回傳的 passkey 資料格式不正確')
  }
  const bytes = new Uint8Array(new ArrayBuffer(binary.length))
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i)
  return bytes
}

/** Whether this browser can use passkeys at all. */
export function passkeysSupported(): boolean {
  const scope = globalThis as { PublicKeyCredential?: unknown; navigator?: { credentials?: unknown } }
  return !!scope.PublicKeyCredential && !!scope.navigator?.credentials
}

type Credentials = Pick<CredentialsContainer, 'create' | 'get'>

function browserCredentials(): Credentials {
  if (!passkeysSupported()) throw new PasskeyError('這個瀏覽器不支援 passkey')
  return navigator.credentials
}

/** A friendly message for what navigator.credentials threw. */
export function passkeyFailure(error: unknown, creating: boolean): PasskeyError {
  if (error instanceof PasskeyError) return error
  const name = error instanceof Error || (typeof error === 'object' && error !== null && 'name' in error)
    ? String((error as { name: unknown }).name)
    : ''
  switch (name) {
    case 'NotAllowedError':
    case 'AbortError':
      return new PasskeyError('已取消，或逾時未完成 passkey 驗證', true)
    case 'InvalidStateError':
      return new PasskeyError(creating ? '這個裝置上已經有這個網站的 passkey' : 'passkey 驗證失敗')
    case 'SecurityError':
      return new PasskeyError('這個網址不能使用 passkey（需要主機名稱與 HTTPS，或 localhost）')
    case 'NotSupportedError':
      return new PasskeyError('這個裝置不支援所需的 passkey 類型')
    default:
      return new PasskeyError(error instanceof Error ? error.message : String(error))
  }
}

/** navigator.credentials.create options from the server's JSON. */
export function creationOptions(options: PasskeyCreationOptionsJSON): PublicKeyCredentialCreationOptions {
  return {
    challenge: base64urlDecode(options.challenge),
    rp: { id: options.rp.id, name: options.rp.name },
    user: { id: base64urlDecode(options.user.id), name: options.user.name, displayName: options.user.displayName },
    pubKeyCredParams: options.pubKeyCredParams.map((p) => ({ type: p.type, alg: p.alg })),
    timeout: options.timeout,
    attestation: options.attestation,
    excludeCredentials: options.excludeCredentials.map((c) => ({ type: c.type, id: base64urlDecode(c.id) })),
    authenticatorSelection: {
      residentKey: options.authenticatorSelection.residentKey,
      requireResidentKey: options.authenticatorSelection.residentKey === 'required',
      userVerification: options.authenticatorSelection.userVerification,
    },
  }
}

/** navigator.credentials.get options from the server's JSON. */
export function requestOptions(options: PasskeyRequestOptionsJSON): PublicKeyCredentialRequestOptions {
  return {
    challenge: base64urlDecode(options.challenge),
    rpId: options.rpId,
    timeout: options.timeout,
    userVerification: options.userVerification,
    ...(options.allowCredentials
      ? { allowCredentials: options.allowCredentials.map((c) => ({ type: c.type, id: base64urlDecode(c.id) })) }
      : {}),
  }
}

/** Creates a passkey; the body for POST /api/mfa/passkeys (without the name). */
export async function createPasskey(
  options: PasskeyCreationOptionsJSON,
  credentials: Credentials = browserCredentials(),
): Promise<PasskeyRegistrationBody> {
  let credential: Credential | null
  try {
    credential = await credentials.create({ publicKey: creationOptions(options) })
  } catch (e) {
    throw passkeyFailure(e, true)
  }
  if (!credential) throw new PasskeyError('已取消，或逾時未完成 passkey 驗證', true)
  const pk = credential as PublicKeyCredential
  const response = pk.response as AuthenticatorAttestationResponse
  if (typeof response.getPublicKey !== 'function' || typeof response.getAuthenticatorData !== 'function') {
    throw new PasskeyError('這個瀏覽器版本太舊，無法建立 passkey；請更新瀏覽器')
  }
  const publicKey = response.getPublicKey()
  if (!publicKey) {
    throw new PasskeyError('瀏覽器沒有提供公鑰：瀏覽器版本太舊，或這個裝置使用不支援的演算法')
  }
  return {
    challenge: options.challenge,
    id: base64urlEncode(pk.rawId),
    client_data_json: base64urlEncode(response.clientDataJSON),
    authenticator_data: base64urlEncode(response.getAuthenticatorData()),
    public_key: base64urlEncode(publicKey),
    public_key_algorithm: response.getPublicKeyAlgorithm(),
  }
}

/** Signs with a passkey; the body for POST /api/login/passkey and POST /api/reauth/passkey. */
export async function getPasskey(
  options: PasskeyRequestOptionsJSON,
  credentials: Credentials = browserCredentials(),
): Promise<PasskeyLoginBody> {
  let credential: Credential | null
  try {
    credential = await credentials.get({ publicKey: requestOptions(options) })
  } catch (e) {
    throw passkeyFailure(e, false)
  }
  if (!credential) throw new PasskeyError('已取消，或逾時未完成 passkey 驗證', true)
  const pk = credential as PublicKeyCredential
  const response = pk.response as AuthenticatorAssertionResponse
  return {
    challenge: options.challenge,
    id: base64urlEncode(pk.rawId),
    client_data_json: base64urlEncode(response.clientDataJSON),
    authenticator_data: base64urlEncode(response.authenticatorData),
    signature: base64urlEncode(response.signature),
  }
}

/** A default name for a new passkey from the browser and OS. */
export function guessPasskeyName(userAgent: string): string {
  const os = /iPhone|iPad/.test(userAgent)
    ? 'iOS'
    : /Android/.test(userAgent)
      ? 'Android'
      : /Mac OS X|Macintosh/.test(userAgent)
        ? 'macOS'
        : /Windows/.test(userAgent)
          ? 'Windows'
          : /Linux|X11/.test(userAgent)
            ? 'Linux'
            : ''
  const browser = /Edg\//.test(userAgent)
    ? 'Edge'
    : /Firefox\//.test(userAgent)
      ? 'Firefox'
      : /Chrome\/|CriOS\//.test(userAgent)
        ? 'Chrome'
        : /Safari\//.test(userAgent)
          ? 'Safari'
          : ''
  const parts = [browser, os].filter(Boolean)
  return parts.length ? parts.join(' / ') : 'Passkey'
}
