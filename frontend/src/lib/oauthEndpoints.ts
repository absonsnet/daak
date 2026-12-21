// Transport policy for custom ("bring your own app") OAuth endpoints
// (upstream Aerion v0.3.7 security item #17): endpoints must use
// https, with plain http allowed only on loopback hosts for local
// development. This mirrors the backend check in
// internal/oauth2/endpoints.go so the form can refuse a clear-text
// endpoint before sign-in starts; the backend re-checks at setup,
// discovery and every token refresh regardless.

function isLoopbackHost(hostname: string): boolean {
  const host = hostname.toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '')
  if (host === 'localhost' || host === '::1') return true
  const parts = host.split('.')
  return (
    parts.length === 4 &&
    parts[0] === '127' &&
    parts.every((part) => /^\d{1,3}$/.test(part) && Number(part) <= 255)
  )
}

/** True when the endpoint satisfies the https-or-loopback policy. */
export function isSecureOAuthEndpoint(raw: string): boolean {
  let url: URL
  try {
    url = new URL(raw.trim())
  } catch {
    return false
  }
  if (!url.hostname || url.username || url.password || url.hash) return false
  if (url.protocol === 'https:') return true
  return url.protocol === 'http:' && isLoopbackHost(url.hostname)
}

export type OAuthEndpointKind = 'authorization' | 'token' | 'userinfo'

/**
 * The first configured endpoint that breaks the policy, or null when
 * every non-empty endpoint is acceptable. Empty values are "not
 * entered yet", not policy violations — readiness is checked
 * separately.
 */
export function firstInsecureOAuthEndpoint(
  authorization: string,
  token: string,
  userinfo: string
): OAuthEndpointKind | null {
  if (authorization.trim() && !isSecureOAuthEndpoint(authorization)) return 'authorization'
  if (token.trim() && !isSecureOAuthEndpoint(token)) return 'token'
  if (userinfo.trim() && !isSecureOAuthEndpoint(userinfo)) return 'userinfo'
  return null
}
