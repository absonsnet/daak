<script lang="ts">
  import { onMount, onDestroy } from 'svelte'
  import Icon from '@iconify/svelte'
  // @ts-ignore - wailsjs path
  import { GetAppInfo, CheckForUpdate, DownloadUpdate, OpenDownloadedFile, OpenURL } from '../../../../wailsjs/go/app/App.js'
  import { EventsOn } from '../../../../wailsjs/runtime/runtime'
  import { toasts } from '$lib/stores/toast'
  import { _ } from '$lib/i18n'
  import DaakLogo from '$lib/components/kit/DaakLogo.svelte'
  import { Button } from '$lib/components/ui/button'
  import { getLastUpdateInfo, setLastUpdateInfo } from '$lib/stores/updateCheck.svelte'
  import type { app } from '../../../../wailsjs/go/models'

  interface AppInfo {
    name: string
    version: string
    description: string
    website: string
    license: string
  }

  type UpdateState = 'idle' | 'checking' | 'upToDate' | 'updateAvailable' | 'downloading' | 'downloaded' | 'error'

  let appInfo = $state<AppInfo | null>(null)
  let loading = $state(true)

  let updateState = $state<UpdateState>('idle')
  let updateInfo = $state<app.UpdateInfo | null>(null)
  let updateError = $state('')
  let errorContext = $state<'check' | 'download' | 'open'>('check')
  let downloadProgress = $state({ downloadedBytes: 0, totalBytes: 0, percent: -1 })
  let downloadedPath = $state('')
  let openingFile = $state(false)
  let unsubscribeProgress: (() => void) | null = null

  onMount(async () => {
    // Adopt the startup auto-check's result when there is one, so the
    // tab shows the available update straight away instead of asking
    // for another check.
    const last = getLastUpdateInfo()
    if (last) {
      updateInfo = last
      updateState = last.updateAvailable ? 'updateAvailable' : 'upToDate'
    }
    try {
      appInfo = await GetAppInfo()
    } catch (err) {
      console.error('Failed to load app info:', err)
    } finally {
      loading = false
    }
  })

  onDestroy(() => {
    unsubscribeProgress?.()
    unsubscribeProgress = null
  })

  const PRIVACY_URL = 'https://github.com/absonsnet/daak/blob/main/docs/PRIVACY.md'
  const TERMS_URL = 'https://github.com/absonsnet/daak/blob/main/docs/TERMS.md'

  // Routed through the backend opener so every external link takes the
  // one allowlisted path (appInfo.website included).
  function openExternal(url: string) {
    OpenURL(url).catch((err: unknown) => {
      console.error('Failed to open URL:', err)
      toasts.error($_('toast.linkOpenFailed'))
    })
  }

  function openWebsite() {
    if (appInfo?.website) {
      openExternal(appInfo.website)
    }
  }

  function openPrivacyPolicy() {
    openExternal(PRIVACY_URL)
  }

  function openTermsOfService() {
    openExternal(TERMS_URL)
  }

  function formatBytes(n: number): string {
    if (n < 1024) return n + ' B'
    if (n < 1024 * 1024) return (n / 1024).toFixed(1) + ' KB'
    return (n / (1024 * 1024)).toFixed(1) + ' MB'
  }

  function errorMessage(err: unknown): string {
    return err instanceof Error ? err.message : String(err)
  }

  async function checkForUpdates() {
    updateState = 'checking'
    updateError = ''
    errorContext = 'check'
    try {
      const info = await CheckForUpdate()
      updateInfo = info
      setLastUpdateInfo(info)
      updateState = info.updateAvailable ? 'updateAvailable' : 'upToDate'
    } catch (err) {
      console.error('Failed to check for updates:', err)
      updateError = errorMessage(err)
      updateState = 'error'
    }
  }

  function onDownloadProgress(payload: { downloadedBytes: number; totalBytes: number; percent: number }) {
    downloadProgress = {
      downloadedBytes: payload.downloadedBytes ?? 0,
      totalBytes: payload.totalBytes ?? 0,
      percent: payload.percent ?? -1,
    }
  }

  async function downloadUpdate() {
    if (!updateInfo?.downloadUrl) return
    updateState = 'downloading'
    updateError = ''
    errorContext = 'download'
    downloadProgress = { downloadedBytes: 0, totalBytes: 0, percent: -1 }
    unsubscribeProgress?.()
    unsubscribeProgress = EventsOn('update:download-progress', onDownloadProgress)
    try {
      downloadedPath = await DownloadUpdate(updateInfo.downloadUrl)
      updateState = 'downloaded'
    } catch (err) {
      console.error('Failed to download update:', err)
      updateError = errorMessage(err)
      updateState = 'error'
    } finally {
      unsubscribeProgress?.()
      unsubscribeProgress = null
    }
  }

  async function openDownloadedFile() {
    if (!downloadedPath) return
    openingFile = true
    try {
      await OpenDownloadedFile(downloadedPath)
    } catch (err) {
      console.error('Failed to open downloaded file:', err)
      updateError = errorMessage(err)
      errorContext = 'open'
      updateState = 'error'
    } finally {
      openingFile = false
    }
  }

  // "Try again" repeats the step that failed: a failed download retries
  // the download, a failed open retries opening, anything else re-checks.
  function retryUpdateAction() {
    if (errorContext === 'download' && updateInfo?.downloadUrl) {
      void downloadUpdate()
    } else if (errorContext === 'open' && downloadedPath) {
      void openDownloadedFile()
    } else {
      void checkForUpdates()
    }
  }
</script>

<div class="flex flex-col items-center justify-center py-6 space-y-6">
  {#if loading}
    <Icon icon="mdi:loading" class="w-8 h-8 animate-spin text-muted-foreground" />
  {:else if appInfo}
    <!-- Logo + App Name & Version -->
    <div class="flex flex-col items-center space-y-2">
      <!-- Daak logo: envelope in the mint-to-emerald gradient (inline vector of the approved mark) -->
      <DaakLogo class="w-24 h-24" label="{appInfo.name} Logo" />
      <div class="text-center space-y-1">
        <h2 class="text-2xl font-bold text-foreground">{appInfo.name}</h2>
        <p class="text-sm text-muted-foreground">{$_('settingsAbout.version', { values: { version: appInfo.version } })}</p>
      </div>
    </div>

    <!-- Description -->
    <p class="text-center text-sm text-muted-foreground max-w-xs">
      {appInfo.description}
    </p>

    <!-- Updates -->
    <div class="w-full max-w-sm rounded-md border border-border px-3 py-3 space-y-2">
      <div class="flex items-center gap-2">
        <Icon icon="mdi:update" class="w-5 h-5 text-muted-foreground" />
        <h3 class="text-sm font-medium">{$_('settingsAbout.checkForUpdates')}</h3>
      </div>

      {#if updateState === 'idle'}
        <Button variant="outline" size="sm" onclick={checkForUpdates}>
          {$_('settingsAbout.checkForUpdates')}
        </Button>
      {:else if updateState === 'checking'}
        <div class="flex items-center gap-2 text-sm text-muted-foreground">
          <Icon icon="mdi:loading" class="w-4 h-4 animate-spin" />
          <span>{$_('settingsAbout.checkingForUpdates')}</span>
        </div>
        <Button variant="outline" size="sm" disabled>
          {$_('settingsAbout.checkForUpdates')}
        </Button>
      {:else if updateState === 'upToDate'}
        <p class="text-sm text-muted-foreground">
          {$_('settingsAbout.upToDate', { values: { version: updateInfo?.latestVersion ?? appInfo.version } })}
        </p>
        <Button variant="outline" size="sm" onclick={checkForUpdates}>
          {$_('settingsAbout.checkForUpdates')}
        </Button>
      {:else if updateState === 'updateAvailable' && updateInfo}
        <p class="text-sm font-medium">
          {$_('settingsAbout.updateAvailable', { values: { version: updateInfo.latestVersion } })}
        </p>
        {#if updateInfo.assetName}
          <p class="text-sm text-muted-foreground">
            {$_('settingsAbout.fileName', { values: { name: updateInfo.assetName } })}
          </p>
        {/if}
        <Button size="sm" onclick={downloadUpdate}>
          {$_('settingsAbout.downloadUpdate')}
        </Button>
      {:else if updateState === 'downloading'}
        <p class="text-sm text-muted-foreground">{$_('settingsAbout.downloadingUpdate')}</p>
        <div
          class="h-2 w-full overflow-hidden rounded-full bg-muted"
          role="progressbar"
          aria-valuemin={0}
          aria-valuemax={100}
          aria-valuenow={downloadProgress.percent >= 0 ? downloadProgress.percent : null}
        >
          {#if downloadProgress.percent >= 0}
            <div class="h-full rounded-full bg-primary transition-all" style="width: {downloadProgress.percent}%"></div>
          {:else}
            <div class="h-full w-1/3 rounded-full bg-primary animate-pulse"></div>
          {/if}
        </div>
        <p class="text-sm text-muted-foreground">
          {#if downloadProgress.percent >= 0 && downloadProgress.totalBytes > 0}
            {$_('settingsAbout.downloadProgress', {
              values: {
                downloaded: formatBytes(downloadProgress.downloadedBytes),
                total: formatBytes(downloadProgress.totalBytes),
                percent: downloadProgress.percent,
              },
            })}
          {:else}
            {$_('settingsAbout.downloadingUnknownSize', {
              values: { downloaded: formatBytes(downloadProgress.downloadedBytes) },
            })}
          {/if}
        </p>
      {:else if updateState === 'downloaded'}
        <p class="text-sm font-medium">{$_('settingsAbout.downloadComplete')}</p>
        <p class="text-sm text-muted-foreground break-all">
          {$_('settingsAbout.downloadedTo', { values: { path: downloadedPath } })}
        </p>
        <p class="text-sm text-muted-foreground">
          {$_('settingsAbout.updateInstallNote')}
        </p>
        <Button size="sm" onclick={openDownloadedFile} disabled={openingFile}>
          {#if openingFile}
            <Icon icon="mdi:loading" class="w-4 h-4 animate-spin" />
          {/if}
          {$_('settingsAbout.openFile')}
        </Button>
      {:else if updateState === 'error'}
        <p class="text-sm font-medium text-destructive">
          {#if errorContext === 'download'}
            {$_('settingsAbout.downloadFailed')}
          {:else if errorContext === 'open'}
            {$_('settingsAbout.openFailed')}
          {:else}
            {$_('settingsAbout.checkFailed')}
          {/if}
        </p>
        {#if updateError}
          <p class="text-sm text-muted-foreground break-words">{updateError}</p>
        {/if}
        <Button variant="outline" size="sm" onclick={retryUpdateAction}>
          {$_('settingsAbout.retry')}
        </Button>
      {/if}
    </div>

    <!-- Links -->
    <div class="flex flex-col items-center gap-2">
      <button
        onclick={openWebsite}
        class="flex items-center gap-2 text-sm text-primary hover:underline transition-colors"
      >
        <Icon icon="mdi:github" class="w-5 h-5" />
        <span>{$_('settingsAbout.github')}</span>
      </button>
      <button
        onclick={openPrivacyPolicy}
        class="flex items-center gap-2 text-sm text-primary hover:underline transition-colors"
      >
        <Icon icon="mdi:shield-account" class="w-5 h-5" />
        <span>{$_('settingsAbout.privacyPolicy')}</span>
      </button>
      <button
        onclick={openTermsOfService}
        class="flex items-center gap-2 text-sm text-primary hover:underline transition-colors"
      >
        <Icon icon="mdi:file-document" class="w-5 h-5" />
        <span>{$_('settingsAbout.termsOfUse')}</span>
      </button>
    </div>

  {:else}
    <p class="text-muted-foreground">{$_('settingsAbout.failedToLoad')}</p>
  {/if}
</div>
