// External-link validation shared by every surface that renders a URL it
// did not author itself (message bodies, synced contacts, calendar text).
//
// The backend opener (App.OpenURL / ViewerApp.OpenURL) is the authority:
// it enforces the same http/https/mailto allowlist before handing the URL
// to the system browser. This module is the frontend half of that rule —
// it decides whether a URL may be presented as a link at all, and it
// normalises the URL (lower-cased scheme, percent-encoded path) so a
// legitimate "HTTPS://…" link reaches the backend in the form it accepts.
//
// There is deliberately no fallback opener. If the backend refuses a URL,
// the caller surfaces an error; nothing may route around the allowlist
// through the webview runtime's own browser opener.

const ALLOWED_PROTOCOLS = new Set(['http:', 'https:', 'mailto:'])

/**
 * Returns the normalised URL when it uses an allowed scheme, or null when
 * it must not be opened or rendered as a link (javascript:, file:, data:,
 * vbscript:, scheme-relative, malformed, …).
 */
export function normalisedExternalUrl(raw: string): string | null {
  if (!raw) return null
  // The URL parser silently strips tabs and newlines, which would let
  // "java\tscript:…" or "ht\ntps://…" slip past a naive prefix check.
  // Reject control characters outright instead of guessing at intent.
  // eslint-disable-next-line no-control-regex
  if (/[\u0000-\u001f\u007f]/.test(raw)) return null

  let parsed: URL
  try {
    parsed = new URL(raw.trim())
  } catch {
    return null
  }

  if (!ALLOWED_PROTOCOLS.has(parsed.protocol)) return null
  // http(s) links need a host; "https:example.com" or "https:///path"
  // would hand the system handler something other than a web address.
  if ((parsed.protocol === 'http:' || parsed.protocol === 'https:') && !parsed.hostname) {
    return null
  }
  if (parsed.protocol === 'mailto:' && !parsed.pathname) return null

  return parsed.href
}

export function isAllowedExternalUrl(raw: string): boolean {
  return normalisedExternalUrl(raw) !== null
}
