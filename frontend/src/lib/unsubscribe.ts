// Shared unsubscribe click flow (Phase C, Gmail behaviour), used by
// the message header button and the list-row context menu so the two
// surfaces cannot drift.
//
// The confirm dialog is the consent: one-click fires the silent POST
// only after the user confirms method + target in the dialog. This
// module cannot render Svelte itself, so the caller renders the
// existing ConfirmDialog component and passes a `confirm` function —
// usually `new ConfirmDialogRequester().request` — and the flow
// proceeds only when it resolves true. A caller that passes no
// `confirm` never unsubscribes. The follow-up extras (move existing
// mail to Trash, auto-delete future mail) are offered as toast actions
// afterwards — each is created only when tapped. For spam mail the
// Block sender action (both extras at once) comes first, because
// unsubscribing from genuine spam can confirm the address is live.
//
// One-click failure: when the headers also carry a mailto URI, the
// failure toast offers "send the unsubscribe email instead" as an
// action. It is only ever offered — the flow never silently switches
// methods.
import { get } from 'svelte/store'
import { _ } from '$lib/i18n'
import { toasts } from '$lib/stores/toast'
import {
  GetUnsubscribeStatuses,
  UnsubscribeFromMessage,
  UnsubscribeViaMailto,
  UnsubscribeFollowUp,
  OpenURL,
} from '$lib/viewerBindings'
import type { app as appModels } from '../../wailsjs/go/models'
import type { ConfirmRequest } from '$lib/confirmDialog.svelte'

export interface UnsubscribeFlowOptions {
  /** Called when the unsubscribe completes in Daak (flip the button to "Unsubscribed"). */
  onUnsubscribed?: () => void
  /** Called after a follow-up moves the sender's mail (reload the list/viewer). */
  onMoved?: () => void
  /** Status already loaded by the caller (avoids a second backend round-trip). */
  status?: appModels.UnsubscribeStatus
  /** Shows the confirm dialog; the flow proceeds only when it resolves true. */
  confirm?: (req: ConfirmRequest) => Promise<boolean>
}

function t(key: string, values?: Record<string, string | number>): string {
  const translate = get(_)
  return values ? translate(key, { values }) : translate(key)
}

async function handleFollowUp(
  messageId: string,
  moveExisting: boolean,
  autoDelete: boolean,
  senderName: string,
  opts: UnsubscribeFlowOptions
) {
  try {
    await UnsubscribeFollowUp(messageId, moveExisting, autoDelete)
    if (moveExisting && autoDelete) {
      toasts.success(t('viewer.unsubscribeBlockedSender', { sender: senderName }))
    } else if (moveExisting) {
      toasts.success(t('viewer.unsubscribeMovedExisting', { sender: senderName }))
    } else {
      toasts.success(t('viewer.unsubscribeAutoDeleteOn', { sender: senderName }))
    }
    if (moveExisting) opts.onMoved?.()
  } catch (err) {
    console.error('Unsubscribe follow-up failed:', err)
    toasts.error(t('viewer.unsubscribeFollowUpFailed'))
  }
}

/** Handles a completed unsubscribe result the same way for the main
 *  flow and the mailto fallback: browser results open the sender page,
 *  completed ones toast the outcome with the follow-up actions. */
async function handleCompleted(
  result: appModels.UnsubscribeResult,
  messageId: string,
  opts: UnsubscribeFlowOptions
) {
  const senderName = result.senderName || result.senderEmail
  if (result.method === 'already') {
    opts.onUnsubscribed?.()
    toasts.info(t('viewer.alreadyUnsubscribed', { sender: senderName }))
    return
  }
  if (result.method === 'browser') {
    // The sender's page completes it — not done in Daak.
    toasts.info(t('viewer.unsubscribeOpenedInBrowser', { domain: result.domain }))
    if (result.url) {
      try {
        await OpenURL(result.url)
      } catch (err) {
        console.error('Failed to open unsubscribe URL:', err)
        toasts.error(t('viewer.unsubscribeOpenFailed'))
      }
    }
    return
  }
  // Completed in Daak (one-click POST sent, or unsubscribe email sent).
  opts.onUnsubscribed?.()
  const doneKey =
    result.method === 'mailto' ? 'viewer.unsubscribeEmailSent' : 'viewer.unsubscribedFrom'
  const mismatchNote = result.domainMismatch
    ? ' ' + t('viewer.unsubscribeDomainMismatch', { domain: result.domain })
    : ''
  const actions: Array<{ label: string; onClick: () => void }> = []
  if (result.isSpam) {
    actions.push({
      label: t('viewer.unsubscribeBlockSender'),
      onClick: () => handleFollowUp(messageId, true, true, senderName, opts),
    })
  }
  actions.push(
    {
      label: t('viewer.unsubscribeMoveExisting'),
      onClick: () => handleFollowUp(messageId, true, false, senderName, opts),
    },
    {
      label: t('viewer.unsubscribeAutoDelete'),
      onClick: () => handleFollowUp(messageId, false, true, senderName, opts),
    }
  )
  const message = t(doneKey, { sender: senderName }) + mismatchNote
  if (result.domainMismatch) {
    toasts.warning(message, actions)
  } else {
    toasts.success(message, actions)
  }
}

/** Sends the mailto unsubscribe after a failed one-click, when the
 *  user picks the toast action. Same completion handling as the main
 *  flow. */
async function runMailtoFallback(
  messageId: string,
  opts: UnsubscribeFlowOptions
): Promise<void> {
  try {
    const result = await UnsubscribeViaMailto(messageId)
    await handleCompleted(result, messageId, opts)
  } catch (err) {
    console.error('Unsubscribe mailto fallback failed:', err)
    toasts.error(
      `${t('viewer.unsubscribeFailed')}: ${err instanceof Error ? err.message : String(err)}`
    )
  }
}

/** Runs the full click flow for one message. Callers check the backend
 *  status (available, not already done) before calling, and pass the
 *  confirm dialog that gates the action. */
export async function runUnsubscribeFlow(
  messageId: string,
  opts: UnsubscribeFlowOptions = {}
): Promise<void> {
  // Resolve the status: the caller usually already has it.
  let status = opts.status
  if (!status) {
    try {
      const statuses = await GetUnsubscribeStatuses([messageId])
      status = statuses?.[0]
    } catch (err) {
      console.error('Failed to load unsubscribe status:', err)
    }
  }
  if (!status?.available) return
  if (status.alreadyUnsubscribed) {
    opts.onUnsubscribed?.()
    toasts.info(
      t('viewer.alreadyUnsubscribed', { sender: status.senderName || status.senderEmail })
    )
    return
  }

  // Confirm dialog — the consent. It names the method and the target,
  // and flags a domain mismatch, before anything is sent or opened.
  const target = status.target || status.domain
  const descriptionKey = status.fromBody
    ? 'viewer.unsubscribeConfirmBody'
    : status.method === 'one_click'
      ? 'viewer.unsubscribeConfirmOneClick'
      : status.method === 'mailto'
        ? 'viewer.unsubscribeConfirmMailto'
        : 'viewer.unsubscribeConfirmBrowser'
  let description = t(descriptionKey, { target })
  if (status.domainMismatch) {
    description += ' ' + t('viewer.unsubscribeDomainMismatch', { domain: status.domain })
  }
  if (!opts.confirm) {
    // No dialog wired up: refuse rather than unsubscribe unconfirmed.
    console.error('runUnsubscribeFlow called without a confirm dialog')
    toasts.error(t('viewer.unsubscribeFailed'))
    return
  }
  const confirmed = await opts.confirm({
    title: t('viewer.unsubscribeConfirmTitle'),
    description,
    confirmLabel: t('viewer.unsubscribe'),
  })
  if (!confirmed) return

  try {
    const result = await UnsubscribeFromMessage(messageId)
    await handleCompleted(result, messageId, opts)
  } catch (err) {
    console.error('Unsubscribe failed:', err)
    // One-click failed but the headers also carry a mailto URI: offer
    // it as a toast action. Offered, never silently switched to.
    if (status.method === 'one_click' && status.hasMailto) {
      toasts.error(t('viewer.unsubscribeOneClickFailed'), [
        {
          label: t('viewer.unsubscribeSendEmailInstead'),
          onClick: () => void runMailtoFallback(messageId, opts),
        },
      ])
      return
    }
    toasts.error(
      `${t('viewer.unsubscribeFailed')}: ${err instanceof Error ? err.message : String(err)}`
    )
  }
}
