import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { test, after } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

// Transpile the real modules under test with the existing build
// dependencies, mirroring layout.test.mjs.
const directory = await mkdtemp(fileURLToPath(new URL('./.external-link-', import.meta.url)))
after(() => rm(directory, { recursive: true, force: true }))

async function loadModule(name) {
  const source = await readFile(new URL(`../src/lib/${name}.ts`, import.meta.url), 'utf8')
  const javascript = ts.transpileModule(source, {
    compilerOptions: { target: ts.ScriptTarget.ESNext, module: ts.ModuleKind.ESNext },
  }).outputText
  const modulePath = `${directory}/${name}.mjs`
  await writeFile(modulePath, javascript)
  return import(pathToFileURL(modulePath).href)
}

const { normalisedExternalUrl, isAllowedExternalUrl } = await loadModule('externalLink')
const { buildPrintDocument, printContentSecurityPolicy } = await loadModule('printDocument')

test('allowed schemes normalise and pass', () => {
  assert.equal(normalisedExternalUrl('https://example.com/a?b=1'), 'https://example.com/a?b=1')
  assert.equal(normalisedExternalUrl('HTTPS://Example.COM/Path'), 'https://example.com/Path')
  assert.equal(normalisedExternalUrl('http://example.com'), 'http://example.com/')
  assert.equal(normalisedExternalUrl('mailto:someone@example.com'), 'mailto:someone@example.com')
  assert.equal(normalisedExternalUrl('  https://example.com  '), 'https://example.com/')
  // The URL parser repairs missing slashes on special schemes; the
  // normalised form sent to the backend is a plain host URL.
  assert.equal(normalisedExternalUrl('https:example.com'), 'https://example.com/')
  assert.ok(isAllowedExternalUrl('https://example.com'))
})

test('dangerous and malformed URLs are refused', () => {
  for (const raw of [
    'javascript:alert(1)',
    'JaVaScRiPt:alert(1)',
    'java\tscript:alert(1)',
    'file:///etc/passwd',
    'data:text/html,<script>alert(1)</script>',
    'vbscript:msgbox(1)',
    'ftp://example.com/file',
    '//example.com/protocol-relative',
    '/relative/path',
    'example.com/no-scheme',
    'mailto:',
    '',
    'not a url',
  ]) {
    assert.equal(normalisedExternalUrl(raw), null, raw)
    assert.equal(isAllowedExternalUrl(raw), false, raw)
  }
})

test('print CSP blocks remote loads by default', () => {
  const csp = printContentSecurityPolicy(false)
  assert.match(csp, /default-src 'none'/)
  assert.match(csp, /img-src data: blob:(;|$)/)
  assert.match(csp, /media-src data: blob:(;|$)/)
  assert.match(csp, /style-src 'unsafe-inline'(;|$)/)
  assert.match(csp, /font-src data:(;|$)/)
  assert.doesNotMatch(csp, /https?:/)
  assert.doesNotMatch(csp, /'self'/)
})

test('print CSP widens only img/media when remote images were loaded', () => {
  const csp = printContentSecurityPolicy(true)
  assert.match(csp, /img-src data: blob: http: https:/)
  assert.match(csp, /media-src data: blob: http: https:/)
  // Remote stylesheets and fonts stay blocked, matching the viewing frame.
  assert.match(csp, /style-src 'unsafe-inline'(;|$)/)
  assert.match(csp, /font-src data:(;|$)/)
  assert.match(csp, /default-src 'none'/)
})

test('print document carries CSP first and escapes the subject', () => {
  const doc = buildPrintDocument('<img src=x onerror=alert(1)>', ['<section>body</section>'], false)
  const cspAt = doc.indexOf('Content-Security-Policy')
  assert.ok(cspAt > -1)
  assert.ok(cspAt < doc.indexOf('<style>'))
  assert.ok(doc.includes('&lt;img src=x onerror=alert(1)&gt;'))
  assert.ok(doc.includes('<section>body</section>'))
})
