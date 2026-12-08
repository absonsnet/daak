/**
 * In-app update check — shared state between the startup auto-check
 * (App.svelte) and the manual check in Settings → About.
 *
 * Everything here is in-memory only: a dismissed notice stays dismissed
 * for the current session and version, and nothing is persisted.
 */

import { get } from 'svelte/store'
import { _ } from '$lib/i18n'
import { addToast } from './toast'
// @ts-ignore - wailsjs path
import { CheckForUpdate } from '../../../wailsjs/go/app/App.js'
import { EventsEmit } from '../../../wailsjs/runtime/runtime'
import type { app } from '../../../wailsjs/go/models'

// Latest check result, shared so the About tab can show an update the
// startup check already found without making the user check again.
let lastUpdateInfo = $state<app.UpdateInfo | null>(null)

// Version whose update notice has already been shown this session. The
// startup check never toasts twice for the same version.
let dismissedVersion: string | null = null

// The startup check runs once per launch; the guard also stops a second
// call (e.g. a remount) from re-checking.
let startupCheckStarted = false

export function getLastUpdateInfo(): app.UpdateInfo | null {
  return lastUpdateInfo
}

export function setLastUpdateInfo(info: app.UpdateInfo | null) {
  lastUpdateInfo = info
}

/** Open Settings on the About tab (Sidebar listens for this event). */
export function openUpdateSettings() {
  EventsEmit('settings:open', { tab: 'about' })
}

/**
 * One background update check per launch. Never blocks startup, never
 * toasts when up to date or when the check fails — only an available
 * update gets a notice, once per version per session.
 */
export function runStartupUpdateCheck() {
  if (startupCheckStarted) return
  startupCheckStarted = true

  CheckForUpdate()
    .then((info) => {
      lastUpdateInfo = info
      if (!info?.updateAvailable || !info.latestVersion) return
      if (dismissedVersion === info.latestVersion) return
      dismissedVersion = info.latestVersion
      const t = get(_)
      addToast({
        type: 'info',
        message: t('updateCheck.updateAvailable', { values: { version: info.latestVersion } }),
        actions: [
          {
            label: t('updateCheck.viewUpdate'),
            onClick: () => {
              openUpdateSettings()
            },
          },
        ],
      })
    })
    .catch((err) => {
      // Silent on failure: the manual check in Settings → About is the
      // place that reports check errors.
      console.error('Startup update check failed:', err)
    })
}
