// Promise-based wrapper around the ConfirmDialog component.
//
// Some flows live in plain .ts modules (e.g. $lib/unsubscribe.ts) and so
// cannot render a Svelte dialog themselves, yet the dialog must be the
// one shared component, not a second implementation. The pattern is:
//
//   const confirm = new ConfirmDialogRequester()
//   const ok = await confirm.request({ title, description, confirmLabel })
//   <ConfirmDialog bind:open={confirm.open} title={confirm.title}
//     description={confirm.description} confirmLabel={confirm.confirmLabel}
//     onConfirm={confirm.handleConfirm} onCancel={confirm.handleCancel} />
//
// The caller owns the <ConfirmDialog> markup; this class owns only the
// open state and the promise that resolves when the user answers.
// Dismissing the dialog any other way (Escape, backdrop) resolves
// false, via the component's onCancel path.
export interface ConfirmRequest {
  title: string
  description: string
  confirmLabel?: string
  variant?: 'default' | 'destructive'
}

export class ConfirmDialogRequester {
  open = $state(false)
  title = $state('')
  description = $state('')
  confirmLabel = $state('Confirm')
  variant: 'default' | 'destructive' = $state('default')

  #resolve: ((confirmed: boolean) => void) | null = null

  /** Shows the dialog and resolves true only when the user confirms. */
  request(req: ConfirmRequest): Promise<boolean> {
    // A previous request still waiting is answered "no" first: two
    // confirms must never be open at once.
    if (this.#resolve) {
      this.#resolve(false)
      this.#resolve = null
    }
    this.title = req.title
    this.description = req.description
    this.confirmLabel = req.confirmLabel ?? 'Confirm'
    this.variant = req.variant ?? 'default'
    this.open = true
    return new Promise<boolean>((resolve) => {
      this.#resolve = resolve
    })
  }

  handleConfirm = () => {
    this.open = false
    this.#resolve?.(true)
    this.#resolve = null
  }

  handleCancel = () => {
    this.open = false
    this.#resolve?.(false)
    this.#resolve = null
  }
}
