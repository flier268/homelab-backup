// The two steps of a dialog that needs this session's identity confirmed
// (account changes, destructive tasks): the confirmation (the administrator
// password or a passkey: POST /api/reauth or /api/reauth/passkey), then the
// change itself. An opening skips the confirmation while the session's
// window lives (SessionInfo.reauth_expires_at); the server still decides,
// and its 403 reauth_required sends the dialog back to the confirmation.

import { ref, watch, type Ref } from 'vue'
import { forgetReauth, REAUTH_EXPIRED, reauthLive, reauthRequired } from '../domain/mfa'

export function useReauthGate(visible: Ref<boolean>) {
  const confirmed = ref(reauthLive())
  /** Shown on the confirmation step (why it is asked again). */
  const notice = ref('')
  /** Changes on every return to the confirmation, to start it afresh. */
  const round = ref(0)

  function restart(message = ''): void {
    confirmed.value = false
    notice.value = message
    round.value++
  }

  // On opening; on closing only a confirmation in progress starts afresh
  // (forgets a typed password), the closing dialog keeps any other content.
  watch(visible, (open) => {
    if (open) {
      restart()
      confirmed.value = reauthLive()
    } else if (!confirmed.value) {
      restart()
    }
  })

  /** Goes back to the confirmation when error says it expired; true then. */
  function expiredBy(error: unknown): boolean {
    if (!reauthRequired(error)) return false
    forgetReauth()
    restart(REAUTH_EXPIRED)
    return true
  }

  return {
    confirmed,
    notice,
    round,
    confirm: () => {
      confirmed.value = true
      notice.value = ''
    },
    expiredBy,
    /** Back to the confirmation with message. */
    restart,
  }
}
