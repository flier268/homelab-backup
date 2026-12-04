// @vitest-environment happy-dom

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { nextTick } from 'vue'
import App from '../src/App.vue'
import { parseHash, routeHash } from '../src/composables/useHashNavigation'
import { resetSessionForTests } from '../src/composables/useSession'
import { installFakeApi, sessionInfo, signedInApi } from './helpers/fakeApi'

let wrapper: VueWrapper | undefined

async function mountApp(): Promise<VueWrapper> {
  wrapper = mount(App, {
    attachTo: document.body,
    global: {
      plugins: [ElementPlus],
    },
  })
  await flushPromises()
  return wrapper
}

async function openLocalEditor(): Promise<void> {
  await wrapper!.find('input[type="radio"][value="local"]').setValue(true)
  await nextTick()
}

beforeEach(() => {
  resetSessionForTests()
  signedInApi()
})

afterEach(() => {
  wrapper?.unmount()
  wrapper = undefined
  resetSessionForTests()
  vi.unstubAllGlobals()
})

describe('App', () => {
  it('mounts the service editor and switches to the global editor', async () => {
    window.location.hash = '#/editor/overview'
    wrapper = await mountApp()
    await openLocalEditor()

    expect(wrapper.text()).toContain('基本資料與排程')
    expect(wrapper.text()).toContain('服務識別')

    wrapper.findComponent({ name: 'ElDropdown' }).vm.$emit('command', 'global')
    await nextTick()

    expect(wrapper.text()).toContain('主機與服務位置')
    expect(wrapper.text()).toContain('受保護的 backup.yaml')
    expect(wrapper.text()).not.toContain('Trusted data roots')
  })

  it('switches between the integrated editor and guide', async () => {
    window.location.hash = '#/editor/overview'
    wrapper = await mountApp()
    await openLocalEditor()

    const guideButton = wrapper.findAll('button').find(
      (button) => button.text() === '指南',
    )
    await guideButton!.trigger('click')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()

    expect(wrapper.text()).toContain('部署與維運指南')
    expect(wrapper.text()).toContain('從部署到災難復原')
    expect(wrapper.text()).toContain('一致性模式')

    const editorButton = wrapper.findAll('button').find(
      (button) => button.text().includes('設定編輯器'),
    )
    await editorButton!.trigger('click')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()
    expect(wrapper.text()).toContain('服務識別')
  })

  it('preserves unsaved editor state while viewing the guide', async () => {
    window.location.hash = '#/editor/overview'
    wrapper = await mountApp()
    await openLocalEditor()

    const serviceInput = wrapper.find('input[placeholder="minecraft"]')
    await serviceInput.setValue('custom-service')

    const guideButton = wrapper.findAll('button').find(
      (button) => button.text() === '指南',
    )
    await guideButton!.trigger('click')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()

    const editorButton = wrapper.findAll('button').find(
      (button) => button.text().includes('設定編輯器'),
    )
    await editorButton!.trigger('click')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()

    expect(wrapper.find('input[placeholder="minecraft"]').element)
      .toHaveProperty('value', 'custom-service')
  })

  it('does not let the hidden editor rewrite guide navigation', async () => {
    window.location.hash = '#/editor/overview'
    wrapper = await mountApp()

    window.location.hash = '#/guide/goal'
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()
    window.location.hash = '#/guide/sources'
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()
    await nextTick()

    expect(window.location.hash).toBe('#/guide/sources')
  })

  it('opens the editor section associated with a guide chapter', async () => {
    window.location.hash = '#/guide/sources'
    wrapper = await mountApp()

    expect(wrapper.text()).toContain('Bind mount 與 named volume')
    const relatedEditorButton = wrapper.findAll('button').find(
      (button) => button.text().includes('前往對應編輯器'),
    )
    expect(relatedEditorButton).toBeDefined()
    await relatedEditorButton!.trigger('click')
    window.dispatchEvent(new HashChangeEvent('hashchange'))
    await nextTick()

    expect(window.location.hash).toBe('#/editor/sources')
    await openLocalEditor()
    expect(wrapper.text()).toContain('從檔案清單分組')
  })

  it('defaults to the dashboard and creates stable hashes', () => {
    expect(parseHash('')).toEqual({ view: 'dashboard', section: '' })
    expect(parseHash('#/nonsense')).toEqual({ view: 'dashboard', section: '' })
    expect(parseHash('#/editor')).toEqual({ view: 'editor', section: 'overview' })
    expect(parseHash('#/snapshots')).toEqual({ view: 'snapshots', section: '' })
    expect(routeHash('guide', 'global-config')).toBe('#/guide/global-config')
    expect(routeHash('editor', 'actions')).toBe('#/editor/actions')
  })

  it('shows the sign-in page when there is no session, and the dashboard after signing in', async () => {
    const { requests } = installFakeApi({
      'GET /api/session': () => ({ status: 401, body: { error: 'sign in first' } }),
      'POST /api/login': (r) =>
        (r.body as { password: string }).password === 'correct horse battery'
          ? { status: 200, body: sessionInfo({ csrf: 'fresh' }) }
          : { status: 401, body: { error: 'wrong password' } },
      'GET /api/dashboard': () => ({ status: 200, body: { now: '2026-12-03T12:00:00Z', version: '1.3.0', host_id: 'server-a', repository: '/mnt/backup', config_error: null, lock: null, lock_error: null, services: [], manifest_errors: [], units: [], units_error: null } }),
    })
    window.location.hash = '#/snapshots'
    await mountApp()
    expect(window.location.hash).toBe('#/login')
    expect(wrapper!.text()).toContain('登入 homelab-backup')
    expect(wrapper!.text()).not.toContain('設定編輯器')

    await wrapper!.find('input[type="password"]').setValue('nope')
    await wrapper!.find('form').trigger('submit')
    await flushPromises()
    expect(wrapper!.text()).toContain('密碼錯誤')

    await wrapper!.find('input[type="password"]').setValue('correct horse battery')
    await wrapper!.find('form').trigger('submit')
    await flushPromises()
    expect(window.location.hash).toBe('#/dashboard')
    expect(wrapper!.text()).toContain('儀表板')
    expect(wrapper!.text()).toContain('server-a')
    expect(requests.find((r) => r.path === '/api/login')?.headers['X-CSRF-Token']).toBeUndefined()
  })

  it('returns to the sign-in page with a notice when a request gets 401', async () => {
    installFakeApi({
      'GET /api/session': () => ({ status: 200, body: sessionInfo() }),
      'GET /api/dashboard': () => ({ status: 401, body: { error: 'the session has ended; sign in again' } }),
    })
    window.location.hash = '#/dashboard'
    await mountApp()
    expect(window.location.hash).toBe('#/login')
    expect(wrapper!.text()).toContain('登入已逾時，請重新登入')
  })

  it('signs out with the 登出 button', async () => {
    window.location.hash = '#/dashboard'
    await mountApp()
    const logout = wrapper!.findAll('button').find((b) => b.text() === '登出')
    await logout!.trigger('click')
    await flushPromises()
    expect(window.location.hash).toBe('#/login')
    expect(wrapper!.text()).toContain('已登出')
  })
})
