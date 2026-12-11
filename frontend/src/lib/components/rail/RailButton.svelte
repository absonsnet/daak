<script lang="ts">
  import Icon from '@iconify/svelte'

  interface Props {
    icon: string
    label: string
    /** Selected-tab styling (left accent bar + tint). Action buttons
     *  (Sync All, Settings) leave this off so they never look selected. */
    active?: boolean
    /** aria-pressed value for tab buttons. Omit for plain actions so no
     *  aria-pressed attribute is rendered. */
    pressed?: boolean
    /** Spin the icon (Sync All while a sync is running). */
    spinning?: boolean
    /** Red dot at the top-right corner (Settings, when a contact
     *  source has an error). */
    showErrorDot?: boolean
    onclick: () => void
  }

  const {
    icon,
    label,
    active = false,
    pressed,
    spinning = false,
    showErrorDot = false,
    onclick,
  }: Props = $props()
</script>

<button
  class="daak-rail-btn relative flex items-center justify-center w-12 h-12 border-l-[3px] transition-colors duration-150 cursor-pointer focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary focus-visible:-outline-offset-2 {active
    ? 'is-active border-l-primary text-primary bg-accent/40'
    : 'border-l-transparent text-muted-foreground hover:text-foreground hover:bg-accent/30'}"
  type="button"
  title={label}
  aria-label={label}
  aria-pressed={pressed}
  {onclick}
>
  <Icon {icon} width="22" height="22" class={spinning ? 'animate-spin' : ''} />
  {#if showErrorDot}
    <span
      class="absolute top-1.5 right-1.5 w-2.5 h-2.5 bg-destructive rounded-full border border-background"
      aria-hidden="true"
    ></span>
  {/if}
</button>
