// Print-document construction for ConversationViewer.
//
// The printed body is untrusted message HTML, so the print frame gets the
// same treatment as the viewing frame: a Content-Security-Policy that
// blocks remote loads, plus a sandboxed iframe (see ConversationViewer).
// Without this, printing could fire remote trackers and stylesheet loads
// that viewing had blocked — the blocked <img> placeholders are inert,
// but srcset candidates, <link> stylesheets, CSS @import/url() and media
// sources survive into the printed clone.
//
// Remote images the user explicitly loaded while viewing may print: the
// caller passes allowRemoteImages only when every printed message had its
// remote images loaded, so a still-blocked message in the same thread
// keeps the whole document remote-free. Even then only img/media sources
// widen — remote stylesheets and fonts stay blocked, matching the
// viewing frame's policy.

export function printContentSecurityPolicy(allowRemoteImages: boolean): string {
  const media = allowRemoteImages ? 'data: blob: http: https:' : 'data: blob:'
  return [
    "default-src 'none'",
    `img-src ${media}`,
    `media-src ${media}`,
    // Inline styles carry the message layout; remote stylesheets do not.
    "style-src 'unsafe-inline'",
    'font-src data:',
    "frame-src 'none'",
    "object-src 'none'",
    "base-uri 'none'",
    "form-action 'none'",
  ].join('; ')
}

export function escapePrintText(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

/**
 * Builds the full print document. `blocks` are pre-built per-message HTML
 * sections (headers already escaped by the caller, body HTML as rendered);
 * the subject is escaped here. The CSP meta is the first element in the
 * head so it governs everything that follows.
 */
export function buildPrintDocument(
  subject: string,
  blocks: string[],
  allowRemoteImages: boolean,
): string {
  return `<!DOCTYPE html><html><head><meta charset="utf-8">
      <meta http-equiv="Content-Security-Policy" content="${printContentSecurityPolicy(allowRemoteImages)}">
      <style>
        body { font-family: -apple-system, "Segoe UI", Roboto, Helvetica, Arial, sans-serif; color: #000; background: #fff; margin: 0; padding: 0; font-size: 12px; line-height: 1.45; }
        h1 { font-size: 15px; margin: 0 0 14px; }
        .msg { margin-bottom: 20px; }
        .msg + .msg { border-top: 2px solid #ddd; padding-top: 14px; }
        .hdr { border-collapse: collapse; margin-bottom: 10px; font-size: 11px; }
        .hdr td { vertical-align: top; padding: 1px 0; }
        .hdr td.lbl { color: #555; font-weight: 600; padding-right: 12px; white-space: nowrap; }
        .body { font-size: 12px; }
        .body img { max-width: 100%; height: auto; }
        @page { margin: 14mm; }
      </style></head>
      <body><h1>${escapePrintText(subject)}</h1>${blocks.join('')}</body></html>`
}
