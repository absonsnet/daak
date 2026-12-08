// Runes-based settings store
// Provides reactive state for application settings

// @ts-ignore - wailsjs path
import { GetMessageListDensity, GetMessageListSortOrder, GetThemeMode, GetButtonStyle, GetShowTitleBar, GetShowUnreadBadge, GetRunBackground, GetStartHidden, GetAutostart, GetLanguage, GetComposerMode, GetMailtoMode, GetComposerFormat, GetNativeTitleBar, GetAlwaysLoadImages, GetDarkMailContent, GetDarkComposerBody, GetAccentBarUnread, GetAccentUnreadStyle, GetShowMessageListCircles, GetShowMessageListProfilePics, GetAlwaysShowMessageCheckbox, GetShowViewerCircles, GetShowMessagePreviewPane, GetMessageOpenMode, GetSpellcheckEnabled, GetSpellcheckLanguages, GetSpellcheckCustomWords, GetWindowControlsSide, GetCodeChipClickMode, GetAttentionEnabled, GetAttentionTypeEnabled, GetOtpClipboardClearSeconds } from '../../../wailsjs/go/app/App'
import { setLocale as setI18nLocale, locale as i18nLocale } from '$lib/i18n'
import { get } from 'svelte/store'
import { loadDateFnsLocale, getDateFnsLocale } from '$lib/i18n/dateFnsLocale'
import type { Locale } from 'date-fns'

export type ComposerMode = 'inline' | 'detached'
export type ComposerFormat = 'rich' | 'plain'
export type MessageListDensity = 'micro' | 'compact' | 'standard' | 'large'
export type MessageListSortOrder = 'newest' | 'oldest'
export type ThemeMode =
  | 'system'
  | 'light' | 'light-blue' | 'light-orange' | 'light-balanced' | 'adwaita-light' | 'breeze-light'
  | 'dark' | 'dark-gray' | 'dark-balanced' | 'adwaita-dark' | 'breeze-dark'
  | 'catppuccin-latte' | 'catppuccin-frappe' | 'catppuccin-macchiato' | 'catppuccin-mocha'
  | 'dracula' | 'github-light' | 'github-dark' | 'github-soft-dark' | 'tokyo-night'
  | 'nord-light' | 'nord-dark'
  | 'pop-light' | 'pop-dark'
  | 'yaru-light' | 'yaru-dark'
  | 'vs-code-light' | 'vs-code-dark'

export type ButtonStyle = 'default' | 'geary' | 'kmail' | 'claws' | 'outlook'

export type WindowControlsSide = 'auto' | 'left' | 'right'
export type MessageOpenMode = 'tab' | 'dialog' | 'popup'

// Module-level reactive state
let messageListDensity = $state<MessageListDensity>('standard')
let messageListSortOrder = $state<MessageListSortOrder>('newest')
let themeMode = $state<ThemeMode>('system')
let buttonStyle = $state<ButtonStyle>('default')
let showTitleBar = $state<boolean>(true)
let showUnreadBadge = $state<boolean>(true)
let runBackground = $state<boolean>(false)
let startHidden = $state<boolean>(false)
let autostart = $state<boolean>(false)
let spellcheckEnabled = $state<boolean>(true)
let spellcheckLanguages = $state<string[]>([])
let spellcheckCustomWords = $state<string[]>([])
let language = $state<string>('')
let composerMode = $state<ComposerMode>('inline')
let mailtoMode = $state<ComposerMode>('inline')
let composerFormat = $state<ComposerFormat>('rich')
let nativeTitleBar = $state<boolean>(false)
let windowControlsSide = $state<WindowControlsSide>('auto')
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
let messageOpenMode = $state<MessageOpenMode>('tab')
let codeChipClickMode = $state<string>('copy_mark_read_delete')
let attentionEnabled = $state<boolean>(true)
let attentionTypeVerificationCode = $state<boolean>(true)
let attentionTypeFlightChanged = $state<boolean>(true)
let attentionTypePaymentFailed = $state<boolean>(true)
let attentionTypeDeliveryProblem = $state<boolean>(true)
let otpClipboardClearSeconds = $state<number>(60)

// Getter functions to access the state
export function getMessageListDensity(): MessageListDensity {
  return messageListDensity
}

export function getMessageListSortOrder(): MessageListSortOrder {
  return messageListSortOrder
}

export function getThemeMode(): ThemeMode {
  return themeMode
}

export function getButtonStyle(): ButtonStyle {
  return buttonStyle
}

export function getShowTitleBar(): boolean {
  return showTitleBar
}

export function getRunBackground(): boolean {
  return runBackground
}

export function getShowUnreadBadge(): boolean {
  return showUnreadBadge
}

export function getStartHidden(): boolean {
  return startHidden
}

export function getAutostart(): boolean {
  return autostart
}

export function getSpellcheckEnabled(): boolean {
  return spellcheckEnabled
}

export function getSpellcheckLanguages(): string[] {
  return spellcheckLanguages
}

export function getSpellcheckCustomWords(): string[] {
  return spellcheckCustomWords
}

export function getLanguage(): string {
  return language
}

export function getComposerMode(): ComposerMode {
  return composerMode
}

export function getMailtoMode(): ComposerMode {
  return mailtoMode
}

export function getComposerFormat(): ComposerFormat {
  return composerFormat
}

export function getNativeTitleBar(): boolean {
  return nativeTitleBar
}

export function getWindowControlsSide(): WindowControlsSide {
  return windowControlsSide
}

export function getAlwaysLoadImages(): boolean {
  return alwaysLoadImages
}

export function getDarkMailContent(): boolean {
  return darkMailContent
}

export function getDarkComposerBody(): boolean {
  return darkComposerBody
}

export function getAccentBarUnread(): boolean {
  return accentBarUnread
}

export function getAccentUnreadStyle(): string {
  return accentUnreadStyle
}

export function getShowMessageListCircles(): boolean {
  return showMessageListCircles
}

export function getShowMessageListProfilePics(): boolean {
  return showMessageListProfilePics
}

export function getAlwaysShowMessageCheckbox(): boolean {
  return alwaysShowMessageCheckbox
}

export function getShowViewerCircles(): boolean {
  return showViewerCircles
}

export function getShowMessagePreviewPane(): boolean {
  return showMessagePreviewPane
}

export function getMessageOpenMode(): MessageOpenMode {
  return messageOpenMode
}

// Phase A: code chips + Needs attention
export function getCodeChipClickMode(): string {
  return codeChipClickMode
}
export function setCodeChipClickMode(v: string) {
  codeChipClickMode = v
}
export function getAttentionEnabled(): boolean {
  return attentionEnabled
}
export function setAttentionEnabled(v: boolean) {
  attentionEnabled = v
}
export function getAttentionTypeEnabled(type: string): boolean {
  switch (type) {
    case 'verification_code': return attentionTypeVerificationCode
    case 'flight_changed': return attentionTypeFlightChanged
    case 'payment_failed': return attentionTypePaymentFailed
    case 'delivery_problem': return attentionTypeDeliveryProblem
    default: return true
  }
}
export function setAttentionTypeEnabled(type: string, v: boolean) {
  switch (type) {
    case 'verification_code': attentionTypeVerificationCode = v; break
    case 'flight_changed': attentionTypeFlightChanged = v; break
    case 'payment_failed': attentionTypePaymentFailed = v; break
    case 'delivery_problem': attentionTypeDeliveryProblem = v; break
  }
}
export function getOtpClipboardClearSeconds(): number {
  return otpClipboardClearSeconds
}
export function setOtpClipboardClearSeconds(v: number) {
  otpClipboardClearSeconds = v
}

export function getCurrentDateFnsLocale(): Locale | undefined {
  return getDateFnsLocale(get(i18nLocale) || language || 'en')
}

// Setter functions to update the state
export function setMessageListDensity(density: MessageListDensity) {
  messageListDensity = density
}

export function setMessageListSortOrder(sortOrder: MessageListSortOrder) {
  messageListSortOrder = sortOrder
}

export function setThemeMode(mode: ThemeMode) {
  themeMode = mode
}

export function setButtonStyle(style: ButtonStyle) {
  buttonStyle = style
}

export function setShowTitleBar(show: boolean) {
  showTitleBar = show
}

export function setRunBackground(v: boolean) {
  runBackground = v
}

export function setShowUnreadBadge(v: boolean) {
  showUnreadBadge = v
}

export function setStartHidden(v: boolean) {
  startHidden = v
}

export function setAutostart(v: boolean) {
  autostart = v
}

export function setSpellcheckEnabled(v: boolean) {
  spellcheckEnabled = v
}

export function setSpellcheckLanguages(v: string[]) {
  spellcheckLanguages = v
}

export function setSpellcheckCustomWords(v: string[]) {
  spellcheckCustomWords = v
}

export function setLanguage(lang: string) {
  language = lang
  if (lang) {
    setI18nLocale(lang)
    loadDateFnsLocale(lang)
  }
}

export function setComposerMode(mode: ComposerMode) {
  composerMode = mode
}

export function setMailtoMode(mode: ComposerMode) {
  mailtoMode = mode
}

export function setComposerFormat(format: ComposerFormat) {
  composerFormat = format
}

export function setNativeTitleBar(v: boolean) {
  nativeTitleBar = v
}

export function setWindowControlsSide(v: WindowControlsSide) {
  windowControlsSide = v
}

export function setAlwaysLoadImages(v: boolean) {
  alwaysLoadImages = v
}

export function setDarkMailContent(v: boolean) {
  darkMailContent = v
}

export function setDarkComposerBody(v: boolean) {
  darkComposerBody = v
}

export function setAccentBarUnread(v: boolean) {
  accentBarUnread = v
}

export function setAccentUnreadStyle(v: string) {
  accentUnreadStyle = v
}

export function setShowMessageListCircles(v: boolean) {
  showMessageListCircles = v
}

export function setShowMessageListProfilePics(v: boolean) {
  showMessageListProfilePics = v
}

export function setAlwaysShowMessageCheckbox(v: boolean) {
  alwaysShowMessageCheckbox = v
}

export function setShowViewerCircles(v: boolean) {
  showViewerCircles = v
}

export function setShowMessagePreviewPane(v: boolean) {
  showMessagePreviewPane = v
}

export function setMessageOpenMode(mode: MessageOpenMode) {
  messageOpenMode = mode
}

// Load settings from backend (call on app startup)
export async function loadSettings(): Promise<ThemeMode> {
  try {
    const [density, sortOrder, theme, btnStyle, titleBar, runBg, startHid, showBadge, autoSt, lang, compMode, mailMode, compFormat, nativeTB, alwaysImages, darkMail, darkComposer, accentBar, accentStyle, listCircles, listProfilePics, alwaysCheckbox, viewerCircles, scEnabled, scLangs, scWords, wcSide, previewPane, openMode, chipMode, attnEnabled, attnCode, attnFlight, attnPayment, attnDelivery, otpClearSecs] = await Promise.all([
      GetMessageListDensity(),
      GetMessageListSortOrder(),
      GetThemeMode(),
      GetButtonStyle(),
      GetShowTitleBar(),
      GetRunBackground(),
      GetStartHidden(),
      GetShowUnreadBadge(),
      GetAutostart(),
      GetLanguage(),
      GetComposerMode(),
      GetMailtoMode(),
      GetComposerFormat(),
      GetNativeTitleBar(),
      GetAlwaysLoadImages(),
      GetDarkMailContent(),
      GetDarkComposerBody(),
      GetAccentBarUnread(),
      GetAccentUnreadStyle(),
      GetShowMessageListCircles(),
      GetShowMessageListProfilePics(),
      GetAlwaysShowMessageCheckbox(),
      GetShowViewerCircles(),
      GetSpellcheckEnabled(),
      GetSpellcheckLanguages(),
      GetSpellcheckCustomWords(),
      GetWindowControlsSide(),
      GetShowMessagePreviewPane(),
      GetMessageOpenMode(),
      GetCodeChipClickMode(),
      GetAttentionEnabled(),
      GetAttentionTypeEnabled('verification_code'),
      GetAttentionTypeEnabled('flight_changed'),
      GetAttentionTypeEnabled('payment_failed'),
      GetAttentionTypeEnabled('delivery_problem'),
      GetOtpClipboardClearSeconds(),
    ])
    messageListDensity = (density as MessageListDensity) || 'standard'
    messageListSortOrder = (sortOrder as MessageListSortOrder) || 'newest'
    themeMode = (theme as ThemeMode) || 'system'
    buttonStyle = (btnStyle as ButtonStyle) || 'default'
    showTitleBar = titleBar ?? true // Default to true
    runBackground = runBg ?? false
    startHidden = startHid ?? false
    showUnreadBadge = showBadge ?? true
    autostart = autoSt ?? false
    composerMode = (compMode as ComposerMode) || 'inline'
    mailtoMode = (mailMode as ComposerMode) || 'inline'
    composerFormat = (compFormat as ComposerFormat) || 'rich'
    nativeTitleBar = nativeTB ?? false
    alwaysLoadImages = alwaysImages ?? false
    darkMailContent = darkMail ?? false
    darkComposerBody = darkComposer ?? false
    accentBarUnread = accentBar ?? false
    accentUnreadStyle = accentStyle || 'dot'
    showMessageListCircles = listCircles ?? true
    showMessageListProfilePics = listProfilePics ?? false
    alwaysShowMessageCheckbox = alwaysCheckbox ?? false
    showViewerCircles = viewerCircles ?? true
    showMessagePreviewPane = previewPane ?? true
    messageOpenMode = (openMode as MessageOpenMode) || 'tab'
    spellcheckEnabled = scEnabled ?? true
    spellcheckLanguages = scLangs ?? []
    spellcheckCustomWords = scWords ?? []
    windowControlsSide = (wcSide as WindowControlsSide) || 'auto'
    codeChipClickMode = (chipMode as string) || 'copy_mark_read_delete'
    attentionEnabled = attnEnabled ?? true
    attentionTypeVerificationCode = attnCode ?? true
    attentionTypeFlightChanged = attnFlight ?? true
    attentionTypePaymentFailed = attnPayment ?? true
    attentionTypeDeliveryProblem = attnDelivery ?? true
    otpClipboardClearSeconds = otpClearSecs ?? 60
    // Apply saved language (if set, overrides system detection from initI18n)
    if (lang) {
      language = lang
      setI18nLocale(lang)
      await loadDateFnsLocale(lang)
    }
    return themeMode
  } catch (err) {
    console.error('Failed to load settings:', err)
    return 'system'
  }
}
