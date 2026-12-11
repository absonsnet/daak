<script lang="ts">
  // SidebarFooter — canonical bottom-strip chrome shared by the extension
  // sidebars (calendar, contacts, future extensions). Owns padding, border,
  // font, icon-grid, and crucially the min-height so the strip stays the
  // same rendered size whether the consumer fills 1 or 2 lines of content.
  //
  // The mail sidebar has no footer strip: its Sync All and Settings
  // actions live at the bottom of the rail, so mail gives the folder list
  // the extra height. Calendar and contacts keep this strip because theirs
  // carry extension-specific sync status and settings.
  //
  // Layout: leading on the left (flex-1, min-w-0, items-center so 1-line
  // content centers vertically in the 52px box), trailing on the right
  // (shrink-0).

  import { type Snippet } from 'svelte'

  interface Props {
    /** Left-side content: status icon + label, or any consumer-defined
     *  affordance. 1 or 2 lines — the wrapper's min-h handles either. */
    leading: Snippet
    /** Right-side content: cog button, sync action, etc. Wrapped in a
     *  shrink-0 row so it never gets crowded out by long leading labels. */
    trailing: Snippet
  }

  let { leading, trailing }: Props = $props()
</script>

<div
  class="relative p-3 border-t border-border text-xs text-muted-foreground
         flex items-center justify-between gap-2 min-h-[52px]"
>
  <div class="flex items-center gap-2 min-w-0 flex-1">
    {@render leading()}
  </div>
  <div class="flex items-center gap-1 shrink-0">
    {@render trailing()}
  </div>
</div>
