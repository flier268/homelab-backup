// @vitest-environment happy-dom

// A failed permission or ownership check always says how
// to fix it. These pin the web half: the fix reaches the page.

import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'
import ElementPlus from 'element-plus'
import { ApiError } from '../src/api/client'
import type { WebhookStatus } from '../src/api/types'
import FixHint from '../src/components/shared/FixHint.vue'
import WebhookCard from '../src/components/notifications/WebhookCard.vue'
import { remediationOf } from '../src/domain/permissions'

const command = "sudo chmod 600 -- '/etc/homelab-backup/webhook-ops.url'"

describe('remediationOf', () => {
  it('reads the fix from an API error or a status field', () => {
    expect(remediationOf(new ApiError(503, 'no', null, [], null, { suggested_command: command })))
      .toEqual({ suggested_command: command })
    expect(remediationOf({ error: 'x', suggested_action: 'move the file' })).toEqual({ suggested_action: 'move the file' })
    expect(remediationOf({ error: 'x' })).toBeNull()
    expect(remediationOf(new Error('x'))).toBeNull()
    expect(remediationOf(null)).toBeNull()
  })
})

describe('FixHint', () => {
  it('shows the command with a copy button, the action, or the fallback', () => {
    const plugins = { global: { plugins: [ElementPlus] } }
    const withCommand = mount(FixHint, { props: { remediation: { suggested_command: command } }, ...plugins })
    expect(withCommand.text()).toContain(command)
    expect(withCommand.text()).toContain('複製指令')
    const withAction = mount(FixHint, { props: { remediation: { suggested_action: 'move the file' } }, ...plugins })
    expect(withAction.text()).toBe('move the file')
    const fallback = mount(FixHint, { props: { remediation: null }, slots: { default: 'open the editor' }, ...plugins })
    expect(fallback.text()).toBe('open the editor')
  })
})

describe('WebhookCard', () => {
  it('shows a refused URL file with the command that fixes it', () => {
    const webhook: WebhookStatus = {
      name: 'ops',
      type: 'discord',
      min_level: 'warning',
      events: [],
      enabled: true,
      version: 'v1',
      url_file: {
        field: 'url_file',
        path: '/etc/homelab-backup/webhook-ops.url',
        exists: true,
        version: 'v1',
        modified_at: null,
        error: 'control file must not be accessible by group/others (mode 0644)',
        suggested_command: command,
      },
    }
    const card = mount(WebhookCard, { props: { webhook }, global: { plugins: [ElementPlus] } })
    expect(card.text()).toContain('網址檔需要修正')
    expect(card.text()).not.toContain('網址已設定')
    expect(card.text()).toContain('group/others')
    expect(card.text()).toContain(command)
  })
})
