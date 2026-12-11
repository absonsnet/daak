<script lang="ts">
  import RailButton from './RailButton.svelte'
  import { getRailTabs } from '$lib/stores/extensionRegistry.svelte'
  import { getActiveExtension, setActiveExtension } from '$lib/stores/uiState.svelte'
  import { accountStore } from '$lib/stores/accounts.svelte'
  import { contactSourcesStore } from '$lib/stores/contactSources.svelte'
  import { _ } from '$lib/i18n'
  // @ts-ignore - wailsjs path
  import { EventsEmit } from '../../../../wailsjs/runtime/runtime'

  // The rail is always visible: Mail is always present and always first,
  // extensions follow in their registered Order, and the Sync All and
  // Settings actions sit at the bottom (Settings last), below a spacer.
  // Sync All and Settings used to live in the mail sidebar footer; they
  // moved here so they stay reachable from every pane, including when no
  // extension is enabled.
  let active = $derived(getActiveExtension())
  let tabs = $derived(getRailTabs())

  function select(name: string) {
    setActiveExtension(name)
  }

  // Sync All keeps the old sidebar-footer behaviour exactly: a click
  // starts the comprehensive sync of every account, a click while
  // syncing cancels every running sync, and the icon spins while any
  // sync is running, whoever started it (this button, the keyboard
  // shortcut, or the launch sync). The Sidebar component keeps its
  // exported syncAllAccounts/cancelSync/toggleSync for the keyboard
  // shortcut; both paths call the same account-store methods.
  async function handleSyncAll() {
    const wasSyncing = accountStore.isAnySyncing
    try {
      if (wasSyncing) {
        await accountStore.cancelAllSyncs()
      } else {
        await accountStore.syncAllComplete()
      }
    } catch (err) {
      console.error(wasSyncing ? 'Failed to cancel sync:' : 'Sync failed:', err)
    }
  }

  // Settings opens the one existing SettingsDialog (owned by Sidebar,
  // which stays mounted behind every pane) through the same
  // 'settings:open' event the update notice uses, so there is still a
  // single dialog instance. The General tab is requested explicitly:
  // the old footer gear could reopen on the About tab after the update
  // notice had opened Settings there.
  function openSettings() {
    EventsEmit('settings:open', { tab: 'general' })
  }
</script>

<nav
  class="flex flex-col items-stretch w-12 flex-shrink-0 bg-muted/30 border-r border-border pt-2 pb-2"
  aria-label="Active extension"
>
  <RailButton
    icon="mdi:email"
    label="Mail"
    active={active === 'mail'}
    pressed={active === 'mail'}
    onclick={() => select('mail')}
  />
  {#each tabs as tab (tab.extensionId)}
    <RailButton
      icon={tab.icon || 'mdi:puzzle'}
      label={tab.label}
      active={active === tab.extensionId}
      pressed={active === tab.extensionId}
      onclick={() => select(tab.extensionId)}
    />
  {/each}

  <div class="flex-1" aria-hidden="true"></div>

  <RailButton
    icon="mdi:sync"
    label={$_(accountStore.isAnySyncing ? 'sidebar.clickToCancel' : 'sidebar.syncAllAccounts')}
    spinning={accountStore.isAnySyncing}
    onclick={handleSyncAll}
  />
  <RailButton
    icon="mdi:cog"
    label={$_('sidebar.settings')}
    showErrorDot={contactSourcesStore.hasErrors}
    onclick={openSettings}
  />
</nav>
