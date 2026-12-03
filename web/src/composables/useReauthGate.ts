// The two steps of an account-change dialog: confirm the administrator
// password (POST /api/reauth), then the change itself. Every opening starts
// at the confirmation; an expired confirmation sends the dialog back to it.

import { ref, watch, type Ref } from 'vue'
import { REAUTH_EXPIRED, reauthRequired } from '../domain/mfa'

export function useReauthGate(visible: Ref<boolean>) {
  const confirmed = ref(false)
  /** Shown on the confirmation step (why it is asked again). */
  const notice = ref('')
  /** Changes on every return to the confirmation, to start it afresh. */
  const round = ref(0)

  function restart(message = ''): void {
    confirmed.value = false
    notice.value = message
    round.value++
  }

  watch(visible, () => restart())

  /** Goes back to the confirmation when error says it expired; true then. */
  function expiredBy(error: unknown): boolean {
    if (!reauthRequired(error)) return false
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
