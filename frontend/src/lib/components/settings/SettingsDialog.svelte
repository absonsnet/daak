<script lang="ts">
  import { onMount } from 'svelte'
  import Icon from '@iconify/svelte'
  import * as Dialog from '$lib/components/ui/dialog'
  import * as Tabs from '$lib/components/ui/tabs'
  import { Button } from '$lib/components/ui/button'
  // @ts-ignore - wailsjs path
  import { GetReadReceiptResponsePolicy, SetReadReceiptResponsePolicy, GetMarkAsReadDelay, SetMarkAsReadDelay, GetMessageListDensity, SetMessageListDensity, GetThemeMode, SetThemeMode, GetButtonStyle, SetButtonStyle, GetShowTitleBar, SetShowTitleBar, GetShowUnreadBadge, SetShowUnreadBadge, GetRunBackground, SetRunBackground, GetStartHidden, SetStartHidden, GetAutostart, SetAutostart, GetLanguage, SetLanguage, GetComposerMode, SetComposerMode, GetMailtoMode, SetMailtoMode, GetComposerFormat, SetComposerFormat, GetUndoSendDelay, SetUndoSendDelay, GetNativeTitleBar, SetNativeTitleBar, GetAlwaysLoadImages, SetAlwaysLoadImages, GetDarkMailContent, SetDarkMailContent, GetDarkComposerBody, SetDarkComposerBody, GetAccentBarUnread, SetAccentBarUnread, GetAccentUnreadStyle, SetAccentUnreadStyle, GetShowMessageListCircles, SetShowMessageListCircles, GetShowMessageListProfilePics, SetShowMessageListProfilePics, GetAlwaysShowMessageCheckbox, SetAlwaysShowMessageCheckbox, GetShowViewerCircles, SetShowViewerCircles, GetShowMessagePreviewPane, SetShowMessagePreviewPane, GetMessageOpenMode, SetMessageOpenMode, GetSpellcheckEnabled, SetSpellcheckEnabled, GetSpellcheckLanguages, SetSpellcheckLanguages, GetWindowControlsSide, SetWindowControlsSide, GetCodeChipClickMode, SetCodeChipClickMode, GetAttentionEnabled, SetAttentionEnabled, GetAttentionTypeEnabled, SetAttentionTypeEnabled, GetOtpClipboardClearSeconds, SetOtpClipboardClearSeconds, GetInboxTabDefault, SetInboxTabDefault, GetTranslationSettings, SetTranslationEnabled, SetTranslationMode, SetTranslationTargetLanguage, SetTranslationOnlineProvider, SetTranslationOnlineConsent, SetDeepLAPIKey, GetNotificationPermissionStatus, OpenNotificationSettings, QuitApp } from '../../../../wailsjs/go/app/App.js'
  import { addToast } from '$lib/stores/toast'
  import { setMessageListDensity as updateDensityStore, setThemeMode as updateThemeStore, setButtonStyle as updateButtonStyleStore, setShowTitleBar as updateShowTitleBarStore, setShowUnreadBadge as updateShowUnreadBadgeStore, setRunBackground as updateRunBackgroundStore, setStartHidden as updateStartHiddenStore, setAutostart as updateAutostartStore, setLanguage as updateLanguageStore, setComposerMode as updateComposerModeStore, setMailtoMode as updateMailtoModeStore, setComposerFormat as updateComposerFormatStore, setNativeTitleBar as updateNativeTitleBarStore, setAlwaysLoadImages as updateAlwaysLoadImagesStore, setDarkMailContent as updateDarkMailContentStore, setDarkComposerBody as updateDarkComposerBodyStore, setAccentBarUnread as updateAccentBarUnreadStore, setAccentUnreadStyle as updateAccentUnreadStyleStore, setShowMessageListCircles as updateShowMessageListCirclesStore, setShowMessageListProfilePics as updateShowMessageListProfilePicsStore, setAlwaysShowMessageCheckbox as updateAlwaysShowMessageCheckboxStore, setShowViewerCircles as updateShowViewerCirclesStore, setShowMessagePreviewPane as updateShowMessagePreviewPaneStore, setMessageOpenMode as updateMessageOpenModeStore, setSpellcheckEnabled as updateSpellcheckEnabledStore, setSpellcheckLanguages as updateSpellcheckLanguagesStore, setWindowControlsSide as updateWindowControlsSideStore, setCodeChipClickMode as updateCodeChipClickModeStore, setAttentionEnabled as updateAttentionEnabledStore, setAttentionTypeEnabled as updateAttentionTypeEnabledStore, setOtpClipboardClearSeconds as updateOtpClipboardClearSecondsStore, type MessageListDensity, type ThemeMode, type ButtonStyle, type ComposerMode, type ComposerFormat, type WindowControlsSide, type MessageOpenMode } from '$lib/stores/settings.svelte'
  import { syncSpellcheckLanguagesIfActive, defaultSpellcheckLanguages } from '$lib/spellcheck/settings'
  import { getHideUnifiedSingleAccount, setHideUnifiedSingleAccount } from '$lib/stores/sidebarSettings.svelte'
  import { applyThemeFromMode, applyButtonStyle } from '$lib/stores/theme.svelte'
  import { dialogGuardOpen, dialogGuardClose } from '$lib/stores/dialogGuard'
  import { _ } from '$lib/i18n'
  import ConfirmDialog from '$lib/components/ui/confirm-dialog/ConfirmDialog.svelte'
  import GeneralTab from './GeneralTab.svelte'
  import ComposerTab from './ComposerTab.svelte'
  import ImagesTab from './ImagesTab.svelte'
  import AccountsTab from './AccountsTab.svelte'
  import ContactsTab from './ContactsTab.svelte'
  import ExtensionsTab from './ExtensionsTab.svelte'
  import AboutTab from './AboutTab.svelte'
  import MessagesTab from './MessagesTab.svelte'
  import AttentionTab from './AttentionTab.svelte'
  import CategoriesTab from './CategoriesTab.svelte'
  import TranslationTab from './TranslationTab.svelte'
  import SubscriptionsTab from './SubscriptionsTab.svelte'

  interface Props {
    /** Whether the dialog is open */
    open?: boolean
    /** Callback when dialog should close */
    onClose?: () => void
    /** Tab to show when the dialog opens (e.g. 'about' from the update notice) */
    initialTab?: string
  }

  let {
    open = $bindable(false),
    onClose,
    initialTab = 'general',
  }: Props = $props()

  // Settings state
  let readReceiptResponsePolicy = $state<string>('ask')
  let markAsReadDelaySeconds = $state<number>(1) // Display in seconds, store in ms
  let messageListDensity = $state<string>('standard')
  let themeMode = $state<string>('system')
  let buttonStyle = $state<string>('default')
  let showTitleBar = $state<boolean>(true)
  let runBackground = $state<boolean>(false)
  let startHidden = $state<boolean>(false)
  let showUnreadBadge = $state<boolean>(true)
  let autostart = $state<boolean>(false)
  let language = $state<string>('')
  let composerMode = $state<string>('inline')
  let mailtoMode = $state<string>('inline')
  let composerFormat = $state<string>('rich')
  let undoSendDelay = $state<number>(5)
  let spellcheckEnabled = $state<boolean>(true)
  let spellcheckLanguages = $state<string[]>([])
  let nativeTitleBar = $state<boolean>(false)
  let windowControlsSide = $state<string>('auto')
  let alwaysLoadImages = $state<boolean>(false)
  let darkMailContent = $state<boolean>(false)
  let darkComposerBody = $state<boolean>(false)
  let accentBarUnread = $state<boolean>(false)
  let accentUnreadStyle = $state<string>('dot')
  let showMessageListCircles = $state<boolean>(true)
  let showMessageListProfilePics = $state<boolean>(false)
  let alwaysShowMessageCheckbox = $state<boolean>(false)
  let showViewerCircles = $state<boolean>(true)
  let showMessagePreviewPane = $state<boolean>(true)
  let messageOpenMode = $state<string>('tab')
  let hideUnifiedSingleAccount = $state<boolean>(false)
  let codeChipClickMode = $state<string>('copy_mark_read_delete')
  let otpClipboardClearSeconds = $state<number>(60)
  let attentionEnabled = $state<boolean>(true)
  let attentionTypeVerificationCode = $state<boolean>(true)
  let attentionTypeFlightChanged = $state<boolean>(true)
  let attentionTypePaymentFailed = $state<boolean>(true)
  let attentionTypeDeliveryProblem = $state<boolean>(true)
  let inboxTabDefault = $state<string>('all')
  // macOS notification permission state for the General tab row (null
  // until loaded; the row stays hidden on non-macOS).
  let notificationPermission = $state<{ status: string; platform: string; canOpenSystemSettings: boolean } | null>(null)
  let translateEnabled = $state<boolean>(true)
  let translateMode = $state<string>('prefer_offline')
  let translateTargetLanguage = $state<string>('system')
  let translateOnlineProvider = $state<string>('google')
  let translateConsentGoogle = $state<boolean>(false)
  let translateConsentDeepL = $state<boolean>(false)
  let deeplKeyInput = $state<string>('')
  let deeplKeyCleared = $state<boolean>(false)
  let deeplKeySet = $state<boolean>(false)
  let originalNativeTitleBar = false
  // Snapshot of the saved theme at dialog open time. Used to revert live preview
  // if the dialog closes without Save (Cancel / ESC / click-outside).
  let originalThemeMode = ''
  // Snapshot of the saved button style at dialog open time. Used to revert live preview
  // if the dialog closes without Save (Cancel / ESC / click-outside).
  let originalButtonStyle = ''
  let hasSaved = $state(false)
  let showRestartDialog = $state(false)
  let loading = $state(true)
  let saving = $state(false)
  // Names of the settings whose load failed in the last loadSettings
  // run. While non-empty, Save is disabled: a failed load must never
  // be answered by writing the dialog's hardcoded initial values
  // back over the user's stored settings (fourth-audit finding 11).
  // NOTE: the banner below is plain English until i18n keys exist.
  let loadErrors = $state<string[]>([])
  let loadFailed = $derived(loadErrors.length > 0)
  let activeTab = $state('general')

  // Live theme preview: apply the picker's current value to the document
  // immediately so the user sees what each theme looks like before saving.
  // The revert path is in handleOpenChange when the dialog closes unsaved.
  $effect(() => {
    if (loading || !themeMode) return
    applyThemeFromMode(themeMode as ThemeMode)
  })

  // Live button style preview: apply the picker's current value to the
  // document immediately so the user sees what each style looks like
  // before saving. The revert path is in handleOpenChange when the
  // dialog closes unsaved.
  $effect(() => {
    if (loading || !buttonStyle) return
    applyButtonStyle(buttonStyle as ButtonStyle)
  })

  // Load settings on mount
  onMount(async () => {
    await loadSettings()
  })

  // Also load when dialog opens, and jump to the requested tab
  // (e.g. the update notice opens Settings on the About tab).
  $effect(() => {
    if (open) {
      activeTab = initialTab ?? 'general'
      loadSettings()
    }
  })

  // Activate the dialog guard while open: suppresses background refreshes
  // and routes global keyboard shortcuts (e.g. Ctrl+A) to the dialog inputs
  // instead of the message list / viewer behind it.
  $effect(() => {
    if (open) {
      dialogGuardOpen()
      return () => dialogGuardClose()
    }
  })

  async function loadSettings() {
    loading = true
    hasSaved = false
    loadErrors = []
    // Each setting loads independently (allSettled, not Promise.all):
    // one failed getter used to abort the whole load, leaving the
    // dialog showing its hardcoded initial values — and Save then
    // wrote every one of those defaults back over the user's stored
    // settings. Now a failed getter is recorded in loadErrors and
    // its variable is left untouched (it keeps the store-initialised
    // stored value), and Save stays disabled until every load
    // succeeds. The `??` / `||` fallbacks below are only for getters
    // that SUCCEED with a null/empty stored value, never for a
    // failed load.
    const loads: Array<[string, Promise<unknown>, (v: never) => void]> = [
      ['read receipt policy', GetReadReceiptResponsePolicy(), (v) => { readReceiptResponsePolicy = v as string }],
      ['mark-as-read delay', GetMarkAsReadDelay(), (v) => { markAsReadDelaySeconds = (v as number) < 0 ? -1 : (v as number) / 1000 }],
      ['message list density', GetMessageListDensity(), (v) => { messageListDensity = v as string }],
      ['theme', GetThemeMode(), (v) => { themeMode = v as string; originalThemeMode = v as string }],
      ['button style', GetButtonStyle(), (v) => { buttonStyle = (v as string) || 'default'; originalButtonStyle = (v as string) || 'default' }],
      ['title bar', GetShowTitleBar(), (v) => { showTitleBar = v as boolean }],
      ['run in background', GetRunBackground(), (v) => { runBackground = v as boolean }],
      ['start hidden', GetStartHidden(), (v) => { startHidden = v as boolean }],
      ['unread badge', GetShowUnreadBadge(), (v) => { showUnreadBadge = (v as boolean) ?? true }],
      ['autostart', GetAutostart(), (v) => { autostart = v as boolean }],
      ['language', GetLanguage(), (v) => { language = v as string }],
      ['composer mode', GetComposerMode(), (v) => { composerMode = (v as string) || 'inline' }],
      ['mailto mode', GetMailtoMode(), (v) => { mailtoMode = (v as string) || 'inline' }],
      ['composer format', GetComposerFormat(), (v) => { composerFormat = (v as string) || 'rich' }],
      ['undo send delay', GetUndoSendDelay(), (v) => { undoSendDelay = (v as number) ?? 5 }],
      ['native title bar', GetNativeTitleBar(), (v) => { nativeTitleBar = (v as boolean) ?? false }],
      ['always load images', GetAlwaysLoadImages(), (v) => { alwaysLoadImages = (v as boolean) ?? false }],
      ['dark mail content', GetDarkMailContent(), (v) => { darkMailContent = (v as boolean) ?? false }],
      ['dark composer body', GetDarkComposerBody(), (v) => { darkComposerBody = (v as boolean) ?? false }],
      ['accent bar for unread', GetAccentBarUnread(), (v) => { accentBarUnread = (v as boolean) ?? false }],
      ['accent unread style', GetAccentUnreadStyle(), (v) => { accentUnreadStyle = (v as string) || 'dot' }],
      ['message list circles', GetShowMessageListCircles(), (v) => { showMessageListCircles = (v as boolean) ?? true }],
      ['message list profile pictures', GetShowMessageListProfilePics(), (v) => { showMessageListProfilePics = (v as boolean) ?? false }],
      ['always show message checkbox', GetAlwaysShowMessageCheckbox(), (v) => { alwaysShowMessageCheckbox = (v as boolean) ?? false }],
      ['viewer circles', GetShowViewerCircles(), (v) => { showViewerCircles = (v as boolean) ?? true }],
      ['spellcheck', GetSpellcheckEnabled(), (v) => { spellcheckEnabled = (v as boolean) ?? true }],
      ['spellcheck languages', GetSpellcheckLanguages(), (v) => { const langs = v as string[]; spellcheckLanguages = (langs && langs.length) ? langs : defaultSpellcheckLanguages() }],
      ['window controls side', GetWindowControlsSide(), (v) => { windowControlsSide = (v as string) || 'auto' }],
      ['message preview pane', GetShowMessagePreviewPane(), (v) => { showMessagePreviewPane = (v as boolean) ?? true }],
      ['message open mode', GetMessageOpenMode(), (v) => { messageOpenMode = (v as string) || 'tab' }],
      ['code chip click mode', GetCodeChipClickMode(), (v) => { codeChipClickMode = (v as string) || 'copy_mark_read_delete' }],
      ['OTP clipboard clear delay', GetOtpClipboardClearSeconds(), (v) => { otpClipboardClearSeconds = (v as number) ?? 60 }],
      ['attention', GetAttentionEnabled(), (v) => { attentionEnabled = (v as boolean) ?? true }],
      ['attention: verification codes', GetAttentionTypeEnabled('verification_code'), (v) => { attentionTypeVerificationCode = (v as boolean) ?? true }],
      ['attention: flight changes', GetAttentionTypeEnabled('flight_changed'), (v) => { attentionTypeFlightChanged = (v as boolean) ?? true }],
      ['attention: payment failures', GetAttentionTypeEnabled('payment_failed'), (v) => { attentionTypePaymentFailed = (v as boolean) ?? true }],
      ['attention: delivery problems', GetAttentionTypeEnabled('delivery_problem'), (v) => { attentionTypeDeliveryProblem = (v as boolean) ?? true }],
      ['inbox tab default', GetInboxTabDefault(), (v) => { inboxTabDefault = (v as string) || 'all' }],
      ['translation settings', GetTranslationSettings(''), (v) => {
        const tr = v as { enabled?: boolean; mode?: string; targetLanguage?: string; onlineProvider?: string; consents?: { google?: boolean; deepl?: boolean }; deeplKeySet?: boolean } | null
        if (tr) {
          translateEnabled = tr.enabled ?? true
          translateMode = tr.mode || 'prefer_offline'
          translateTargetLanguage = tr.targetLanguage || 'system'
          translateOnlineProvider = tr.onlineProvider || 'google'
          translateConsentGoogle = tr.consents?.google ?? false
          translateConsentDeepL = tr.consents?.deepl ?? false
          deeplKeySet = tr.deeplKeySet ?? false
          deeplKeyInput = ''
          deeplKeyCleared = false
        }
      }],
      ['notification permission', GetNotificationPermissionStatus(), (v) => { notificationPermission = (v as { status: string; platform: string; canOpenSystemSettings: boolean }) ?? null }],
      ['hide unified when single account', Promise.resolve(getHideUnifiedSingleAccount()), (v) => { hideUnifiedSingleAccount = v as boolean }],
    ]
    const results = await Promise.allSettled(loads.map(([, p]) => p))
    for (let i = 0; i < results.length; i++) {
      const r = results[i]
      if (r.status === 'fulfilled') {
        loads[i][2](r.value as never)
      } else {
        loadErrors.push(loads[i][0])
        console.error(`Failed to load setting "${loads[i][0]}":`, r.reason)
      }
    }
    originalNativeTitleBar = nativeTitleBar
    loading = false
  }

  async function handleSave() {
    // Defence in depth: the Save button is disabled while any load
    // failed, but a programmatic call must not write defaults over
    // stored settings either.
    if (loadFailed) return
    saving = true
    // The display name of the setting whose save failed, if any —
    // named in the error toast so a partial save is not a generic
    // failure (re-audit finding R25).
    let failedSetting: string | null = null
    try {
      // Convert seconds to ms for storage
      const delayMs = markAsReadDelaySeconds < 0 ? -1 : Math.round(markAsReadDelaySeconds * 1000)

      // Save settings sequentially to avoid SQLite lock conflicts.
      // Each step carries its display name: the loop stops at the
      // first failure, so settings after it are skipped and settings
      // before it are already saved — a partial save. The catch
      // below names the failing setting and re-reads the persisted
      // values, so the dialog shows what is actually saved instead
      // of what the user set.
      const steps: Array<{ label: string; run: () => Promise<unknown> }> = [
        { label: $_('settingsGeneral.readReceiptPolicy'), run: () => SetReadReceiptResponsePolicy(readReceiptResponsePolicy) },
        { label: $_('settingsGeneral.markAsReadAfter'), run: () => SetMarkAsReadDelay(delayMs) },
        { label: $_('settingsGeneral.messageListDensity'), run: () => SetMessageListDensity(messageListDensity) },
        { label: $_('settingsGeneral.theme'), run: () => SetThemeMode(themeMode) },
        { label: $_('settingsGeneral.buttonStyle'), run: () => SetButtonStyle(buttonStyle) },
        { label: $_('settingsGeneral.titleBar'), run: () => SetShowTitleBar(showTitleBar) },
        { label: $_('settingsGeneral.runInBackground'), run: () => SetRunBackground(runBackground) },
        { label: $_('settingsGeneral.startHidden'), run: () => SetStartHidden(startHidden) },
        { label: $_('settingsGeneral.showUnreadBadge'), run: () => SetShowUnreadBadge(showUnreadBadge) },
        { label: $_('settingsGeneral.autostartOnLogin'), run: () => SetAutostart(autostart) },
        ...(language ? [{ label: $_('settingsGeneral.language'), run: () => SetLanguage(language) }] : []),
        { label: $_('settings.composerMode'), run: () => SetComposerMode(composerMode) },
        { label: $_('settings.mailtoMode'), run: () => SetMailtoMode(mailtoMode) },
        { label: $_('settings.composerFormat'), run: () => SetComposerFormat(composerFormat) },
        { label: $_('settings.undoSendDelay'), run: () => SetUndoSendDelay(undoSendDelay) },
        { label: $_('spellcheck.enable'), run: () => SetSpellcheckEnabled(spellcheckEnabled) },
        { label: $_('spellcheck.languages'), run: () => SetSpellcheckLanguages(spellcheckLanguages) },
        { label: $_('settingsGeneral.titleBar'), run: () => SetNativeTitleBar(nativeTitleBar) },
        { label: $_('settingsGeneral.windowControls'), run: () => SetWindowControlsSide(windowControlsSide) },
        { label: $_('settingsGeneral.alwaysLoadImages'), run: () => SetAlwaysLoadImages(alwaysLoadImages) },
        { label: $_('settingsGeneral.darkMailContent'), run: () => SetDarkMailContent(darkMailContent) },
        { label: $_('settingsGeneral.darkComposerBody'), run: () => SetDarkComposerBody(darkComposerBody) },
        { label: $_('settingsGeneral.accentBarUnread'), run: () => SetAccentBarUnread(accentBarUnread) },
        { label: $_('settingsGeneral.accentStyle'), run: () => SetAccentUnreadStyle(accentUnreadStyle) },
        { label: $_('settingsGeneral.showMessageListCircles'), run: () => SetShowMessageListCircles(showMessageListCircles) },
        { label: $_('settingsGeneral.showMessageListProfilePics'), run: () => SetShowMessageListProfilePics(showMessageListProfilePics) },
        { label: $_('settingsGeneral.alwaysShowCheckbox'), run: () => SetAlwaysShowMessageCheckbox(alwaysShowMessageCheckbox) },
        { label: $_('settingsGeneral.showViewerCircles'), run: () => SetShowViewerCircles(showViewerCircles) },
        { label: $_('settingsGeneral.showMessagePreviewPane'), run: () => SetShowMessagePreviewPane(showMessagePreviewPane) },
        { label: $_('settingsGeneral.messageOpenMode'), run: () => SetMessageOpenMode(messageOpenMode) },
        { label: $_('settingsGeneral.hideUnifiedSingleAccount'), run: async () => { setHideUnifiedSingleAccount(hideUnifiedSingleAccount) } },
        { label: $_('settingsMessages.codeChipClick'), run: () => SetCodeChipClickMode(codeChipClickMode) },
        { label: $_('settingsMessages.otpClearSeconds'), run: () => SetOtpClipboardClearSeconds(otpClipboardClearSeconds) },
        { label: $_('settingsAttention.enabled'), run: () => SetAttentionEnabled(attentionEnabled) },
        { label: $_('attention.typeVerificationCode'), run: () => SetAttentionTypeEnabled('verification_code', attentionTypeVerificationCode) },
        { label: $_('attention.typeFlightChanged'), run: () => SetAttentionTypeEnabled('flight_changed', attentionTypeFlightChanged) },
        { label: $_('attention.typePaymentFailed'), run: () => SetAttentionTypeEnabled('payment_failed', attentionTypePaymentFailed) },
        { label: $_('attention.typeDeliveryProblem'), run: () => SetAttentionTypeEnabled('delivery_problem', attentionTypeDeliveryProblem) },
        { label: $_('settingsCategories.defaultTab'), run: () => SetInboxTabDefault(inboxTabDefault) },
        { label: $_('settingsTranslation.enabled'), run: () => SetTranslationEnabled(translateEnabled) },
        { label: $_('settingsTranslation.mode'), run: () => SetTranslationMode(translateMode) },
        { label: $_('settingsTranslation.target'), run: () => SetTranslationTargetLanguage(translateTargetLanguage) },
        { label: $_('settingsTranslation.onlineProvider'), run: () => SetTranslationOnlineProvider(translateOnlineProvider) },
        { label: `${$_('settingsTranslation.consentHeading')} (Google)`, run: () => SetTranslationOnlineConsent('google', translateConsentGoogle) },
        { label: `${$_('settingsTranslation.consentHeading')} (DeepL)`, run: () => SetTranslationOnlineConsent('deepl', translateConsentDeepL) },
        // The DeepL key field is empty unless the user typed a new key:
        // only save when a key was typed, or when it was cleared.
        ...(deeplKeyInput
          ? [{ label: $_('settingsTranslation.deeplKey'), run: () => SetDeepLAPIKey(deeplKeyInput) }]
          : deeplKeyCleared
            ? [{ label: $_('settingsTranslation.deeplKey'), run: () => SetDeepLAPIKey('') }]
            : []),
      ]
      for (const step of steps) {
        failedSetting = step.label
        await step.run()
        failedSetting = null
      }
      // Update the reactive stores so UI updates immediately
      updateDensityStore(messageListDensity as MessageListDensity)
      updateThemeStore(themeMode as ThemeMode)
      updateButtonStyleStore(buttonStyle as ButtonStyle)
      updateShowTitleBarStore(showTitleBar)
      updateRunBackgroundStore(runBackground)
      updateStartHiddenStore(startHidden)
      updateShowUnreadBadgeStore(showUnreadBadge)
      updateAutostartStore(autostart)
      if (language) {
        updateLanguageStore(language)
      }
      updateComposerModeStore(composerMode as ComposerMode)
      updateMailtoModeStore(mailtoMode as ComposerMode)
      updateComposerFormatStore(composerFormat as ComposerFormat)
      updateSpellcheckEnabledStore(spellcheckEnabled)
      updateSpellcheckLanguagesStore(spellcheckLanguages)
      syncSpellcheckLanguagesIfActive() // live-apply to an open composer; stays lazy otherwise
      updateNativeTitleBarStore(nativeTitleBar)
      updateWindowControlsSideStore(windowControlsSide as WindowControlsSide)
      updateAlwaysLoadImagesStore(alwaysLoadImages)
      updateDarkMailContentStore(darkMailContent)
      updateDarkComposerBodyStore(darkComposerBody)
      updateAccentBarUnreadStore(accentBarUnread)
      updateAccentUnreadStyleStore(accentUnreadStyle)
      updateShowMessageListCirclesStore(showMessageListCircles)
      updateShowMessageListProfilePicsStore(showMessageListProfilePics)
      updateAlwaysShowMessageCheckboxStore(alwaysShowMessageCheckbox)
      updateShowViewerCirclesStore(showViewerCircles)
      updateShowMessagePreviewPaneStore(showMessagePreviewPane)
      updateMessageOpenModeStore(messageOpenMode as MessageOpenMode)
      updateCodeChipClickModeStore(codeChipClickMode)
      updateOtpClipboardClearSecondsStore(otpClipboardClearSeconds)
      updateAttentionEnabledStore(attentionEnabled)
      updateAttentionTypeEnabledStore('verification_code', attentionTypeVerificationCode)
      updateAttentionTypeEnabledStore('flight_changed', attentionTypeFlightChanged)
      updateAttentionTypeEnabledStore('payment_failed', attentionTypePaymentFailed)
      updateAttentionTypeEnabledStore('delivery_problem', attentionTypeDeliveryProblem)
      addToast({
        type: 'success',
        message: $_('toast.settingsSaved'),
      })
      hasSaved = true
      originalThemeMode = themeMode
      originalButtonStyle = buttonStyle
      // Show restart dialog if native title bar setting changed
      if (nativeTitleBar !== originalNativeTitleBar) {
        originalNativeTitleBar = nativeTitleBar
        showRestartDialog = true
        return
      }
      open = false
      onClose?.()
    } catch (err) {
      console.error('Failed to save settings:', err)
      addToast({
        type: 'error',
        // Name the setting that failed instead of a generic error:
        // everything before it is already saved, everything after
        // it was skipped, and the user needs to know which one.
        message: failedSetting
          ? $_('toast.failedToSaveSetting', { values: { setting: failedSetting } })
          : $_('toast.failedToSaveSettings'),
      })
      // Re-read the persisted settings into the dialog so the
      // toggles show what is actually saved, not what the user set.
      // The dialog stays open: the user can fix the failing setting
      // and save again. (loadSettings also reverts the live theme
      // preview when the theme itself did not save.)
      await loadSettings()
    } finally {
      saving = false
    }
  }

  function revertLivePreview() {
    if (!hasSaved && originalThemeMode && themeMode !== originalThemeMode) {
      applyThemeFromMode(originalThemeMode as ThemeMode)
    }
    if (!hasSaved && originalButtonStyle && buttonStyle !== originalButtonStyle) {
      applyButtonStyle(originalButtonStyle as ButtonStyle)
    }
  }

  function handleCancel() {
    revertLivePreview()
    open = false
    onClose?.()
  }

  function handleOpenChange(isOpen: boolean) {
    open = isOpen
    if (!isOpen) {
      revertLivePreview()
      onClose?.()
    }
  }
</script>

<Dialog.Root bind:open onOpenChange={handleOpenChange}>
  <Dialog.Content class="max-w-3xl" preventCloseAutoFocus onInteractOutside={(e) => e.preventDefault()}>
    <Dialog.Header>
      <Dialog.Title>{$_('settings.title')}</Dialog.Title>
      <Dialog.Description>
        {$_('settings.description')}
      </Dialog.Description>
    </Dialog.Header>

    {#if loading}
      <div class="flex items-center justify-center py-8">
        <Icon icon="mdi:loading" class="w-6 h-6 animate-spin text-muted-foreground" />
      </div>
    {:else}
      {#if loadFailed}
        <div class="mb-4 rounded-md border border-destructive/50 bg-destructive/10 px-3 py-2 text-sm" role="alert">
          <p class="font-medium">Some settings could not be loaded ({loadErrors.join(', ')}). Saving is disabled until they load, so your current settings are not overwritten with defaults.</p>
          <Button variant="outline" size="sm" class="mt-2" onclick={loadSettings}>
            Retry loading settings
          </Button>
        </div>
      {/if}
      <Tabs.Root bind:value={activeTab} class="w-full">
        <!-- Two rows of six: eleven icon+text tabs no longer fit one row
             without the labels running into each other. h-auto overrides
             the shared Tabs.List fixed h-10 so the second row gets its own
             height instead of overflowing onto the content below. -->
        <Tabs.List class="grid h-auto w-full grid-cols-6">
          <Tabs.Trigger value="general" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:settings-2" width="16" height="16" /></span>
            {$_('settings.general')}
          </Tabs.Trigger>
          <Tabs.Trigger value="composer" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:square-pen" width="46" height="46" /></span>
            {$_('settings.composer')}
          </Tabs.Trigger>
          <Tabs.Trigger value="images" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:image" width="16" height="16" /></span>
            {$_('settings.images')}
          </Tabs.Trigger>
          <Tabs.Trigger value="messages" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:message-square-text" width="16" height="16" /></span>
            {$_('settings.messages')}
          </Tabs.Trigger>
          <Tabs.Trigger value="attention" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:bell-ring" width="16" height="16" /></span>
            {$_('settings.attention')}
          </Tabs.Trigger>
          <Tabs.Trigger value="categories" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:layers" width="16" height="16" /></span>
            {$_('settings.categories')}
          </Tabs.Trigger>
          <Tabs.Trigger value="translation" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:languages" width="16" height="16" /></span>
            {$_('settings.translation')}
          </Tabs.Trigger>
          <Tabs.Trigger value="subscriptions" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:mail-minus" width="16" height="16" /></span>
            {$_('settings.subscriptions')}
          </Tabs.Trigger>
          <Tabs.Trigger value="accounts" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:mails" width="16" height="16" /></span>
            {$_('settings.accounts')}
          </Tabs.Trigger>
          <Tabs.Trigger value="contacts" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:contact" width="16" height="16" /></span>
            {$_('settings.contacts')}
          </Tabs.Trigger>
          <Tabs.Trigger value="extensions" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:puzzle" width="16" height="16" /></span>
            {$_('settings.extensions')}
          </Tabs.Trigger>
          <Tabs.Trigger value="about" class="flex items-center gap-2">
            <span class="inline-flex w-4 h-4 items-center justify-center shrink-0"><Icon icon="lucide:info" width="16" height="16" /></span>
            {$_('settings.about')}
          </Tabs.Trigger>
        </Tabs.List>

        <div class="mt-4 h-[350px] overflow-y-auto pl-1 pr-3">
          <Tabs.Content value="general" class="mt-0">
            <GeneralTab
              bind:markAsReadDelaySeconds
              bind:messageListDensity
              bind:themeMode
              bind:buttonStyle
              bind:nativeTitleBar
              bind:showTitleBar
              bind:windowControlsSide
              bind:runBackground
              bind:startHidden
              bind:showUnreadBadge
              bind:autostart
              bind:language
              onDelayChange={(v) => markAsReadDelaySeconds = v}
              onDensityChange={(v) => messageListDensity = v}
              onThemeChange={(v) => themeMode = v}
              onButtonStyleChange={(v) => buttonStyle = v}
              onTitleBarChange={(ntb, stb) => { nativeTitleBar = ntb; showTitleBar = stb }}
              onWindowControlsSideChange={(v) => windowControlsSide = v}
              onRunBackgroundChange={(v) => { runBackground = v; if (!v) startHidden = false }}
              onStartHiddenChange={(v) => { startHidden = v; if (v) runBackground = true }}
              onShowUnreadBadgeChange={(v) => { showUnreadBadge = v }}
              onAutostartChange={(v) => autostart = v}
              onLanguageChange={(v) => language = v}
              bind:accentBarUnread
              bind:accentUnreadStyle
              bind:showMessageListCircles
              bind:showMessageListProfilePics
              bind:alwaysShowMessageCheckbox
              bind:showViewerCircles
              bind:showMessagePreviewPane
              bind:messageOpenMode
              bind:hideUnifiedSingleAccount
              bind:darkMailContent
              bind:darkComposerBody
              bind:notificationPermission
              onOpenNotificationSettings={async () => {
                try {
                  await OpenNotificationSettings()
                } catch (err) {
                  console.error('Failed to open notification settings:', err)
                }
              }}
            />
          </Tabs.Content>

          <Tabs.Content value="composer" class="mt-0">
            <ComposerTab
              bind:composerMode
              bind:mailtoMode
              bind:composerFormat
              bind:readReceiptResponsePolicy
              bind:undoSendDelay
              bind:spellcheckEnabled
              bind:spellcheckLanguages
              onComposerModeChange={(v) => { composerMode = v; if (v === 'detached') mailtoMode = 'detached' }}
              onMailtoModeChange={(v) => mailtoMode = v}
              onFormatChange={(v) => composerFormat = v}
              onPolicyChange={(v) => readReceiptResponsePolicy = v}
              onUndoSendDelayChange={(v) => undoSendDelay = v}
              onSpellcheckEnabledChange={(v) => spellcheckEnabled = v}
              onSpellcheckLanguagesChange={(v) => spellcheckLanguages = v}
            />
          </Tabs.Content>

          <Tabs.Content value="images" class="mt-0">
            <ImagesTab
              bind:alwaysLoadImages
              onAlwaysLoadImagesChange={(v) => alwaysLoadImages = v}
            />
          </Tabs.Content>

          <Tabs.Content value="messages" class="mt-0">
            <MessagesTab
              bind:codeChipClickMode
              bind:otpClipboardClearSeconds
              onCodeChipClickModeChange={(v) => codeChipClickMode = v}
              onOtpClipboardClearSecondsChange={(v) => otpClipboardClearSeconds = v}
            />
          </Tabs.Content>

          <Tabs.Content value="attention" class="mt-0">
            <AttentionTab
              bind:attentionEnabled
              bind:attentionTypeVerificationCode
              bind:attentionTypeFlightChanged
              bind:attentionTypePaymentFailed
              bind:attentionTypeDeliveryProblem
              onAttentionEnabledChange={(v) => attentionEnabled = v}
              onAttentionTypeChange={(type, v) => {
                if (type === 'verification_code') attentionTypeVerificationCode = v
                if (type === 'flight_changed') attentionTypeFlightChanged = v
                if (type === 'payment_failed') attentionTypePaymentFailed = v
                if (type === 'delivery_problem') attentionTypeDeliveryProblem = v
              }}
            />
          </Tabs.Content>

          <Tabs.Content value="categories" class="mt-0">
            <CategoriesTab
              bind:inboxTabDefault
              onInboxTabDefaultChange={(v) => inboxTabDefault = v}
            />
          </Tabs.Content>

          <Tabs.Content value="translation" class="mt-0">
            <TranslationTab
              bind:translateEnabled
              bind:translateMode
              bind:translateTargetLanguage
              bind:translateOnlineProvider
              bind:translateConsentGoogle
              bind:translateConsentDeepL
              bind:deeplKeyInput
              bind:deeplKeyCleared
              bind:deeplKeySet
              onTranslateEnabledChange={(v) => translateEnabled = v}
              onTranslateModeChange={(v) => translateMode = v}
              onTranslateTargetLanguageChange={(v) => translateTargetLanguage = v}
              onTranslateOnlineProviderChange={(v) => translateOnlineProvider = v}
              onTranslateConsentChange={(provider, v) => {
                if (provider === 'google') translateConsentGoogle = v
                if (provider === 'deepl') translateConsentDeepL = v
              }}
              onDeeplKeyInputChange={(v) => deeplKeyInput = v}
              onDeeplKeyClearedChange={(v) => deeplKeyCleared = v}
            />
          </Tabs.Content>

          <Tabs.Content value="subscriptions" class="mt-0">
            <SubscriptionsTab />
          </Tabs.Content>

          <Tabs.Content value="accounts" class="mt-0">
            <AccountsTab />
          </Tabs.Content>

          <Tabs.Content value="contacts" class="mt-0">
            <ContactsTab />
          </Tabs.Content>

          <Tabs.Content value="extensions" class="mt-0">
            <ExtensionsTab />
          </Tabs.Content>

          <Tabs.Content value="about" class="mt-0">
            <AboutTab />
          </Tabs.Content>
        </div>
      </Tabs.Root>

      <!-- Actions - show Save/Cancel on General and Composer tabs -->
      {#if activeTab === 'general' || activeTab === 'composer' || activeTab === 'images' || activeTab === 'messages' || activeTab === 'attention' || activeTab === 'categories' || activeTab === 'translation'}
        <div class="flex items-center justify-end gap-2 pt-4 border-t border-border">
          <Button variant="ghost" onclick={handleCancel} disabled={saving}>
            {$_('common.cancel')}
          </Button>
          <Button onclick={handleSave} disabled={saving || loading || loadFailed}>
            {#if saving}
              <Icon icon="mdi:loading" class="w-4 h-4 mr-2 animate-spin" />
            {/if}
            {$_('common.save')}
          </Button>
        </div>
      {:else}
        <div class="flex items-center justify-end gap-2 pt-4 border-t border-border">
          <Button variant="ghost" onclick={handleCancel}>
            {$_('common.close')}
          </Button>
        </div>
      {/if}
    {/if}
  </Dialog.Content>
</Dialog.Root>

<ConfirmDialog
  bind:open={showRestartDialog}
  title={$_('settingsGeneral.restartRequired')}
  description={$_('settingsGeneral.restartRequiredDescription')}
  confirmLabel={$_('settingsGeneral.quitNow')}
  cancelLabel={$_('settingsGeneral.restartLater')}
  onConfirm={() => QuitApp()}
  onCancel={() => { showRestartDialog = false; open = false; onClose?.() }}
/>
