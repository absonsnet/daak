import assert from 'node:assert/strict'
import { mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { test, after } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import ts from 'typescript'

// Transpile the real module under test with the existing build
// dependencies, mirroring external-link-print.test.mjs.
const directory = await mkdtemp(fileURLToPath(new URL('./.oauth-endpoints-', import.meta.url)))
after(() => rm(directory, { recursive: true, force: true }))

const source = await readFile(new URL('../src/lib/oauthEndpoints.ts', import.meta.url), 'utf8')
const javascript = ts.transpileModule(source, {
  compilerOptions: { target: ts.ScriptTarget.ESNext, module: ts.ModuleKind.ESNext },
}).outputText
const modulePath = `${directory}/oauthEndpoints.mjs`
await writeFile(modulePath, javascript)
const { isSecureOAuthEndpoint, firstInsecureOAuthEndpoint } = await import(
  pathToFileURL(modulePath).href
)

test('https and loopback http endpoints are accepted', () => {
  for (const raw of [
    'https://auth.example.com/authorize',
    'https://auth.example.com:8443/token',
    'http://localhost:8080/authorize',
    'http://127.0.0.1:8080/token',
    'http://127.0.0.2:8080/token',
    'http://[::1]:8080/userinfo',
  ]) {
    assert.ok(isSecureOAuthEndpoint(raw), raw)
  }
})

test('clear-text and malformed endpoints are refused', () => {
  for (const raw of [
    'http://auth.example.com/authorize',
    'http://192.168.1.10/token',
    'http://localhost.evil.example.com/token',
    'ftp://auth.example.com/token',
    'auth.example.com/authorize',
    'https://user:pass@auth.example.com/token',
    'https://auth.example.com/token#fragment',
    '',
    'not a url',
  ]) {
    assert.equal(isSecureOAuthEndpoint(raw), false, raw)
  }
})

test('first insecure endpoint is named; empty userinfo is allowed', () => {
  assert.equal(
    firstInsecureOAuthEndpoint('https://a.example.com/auth', 'https://a.example.com/token', ''),
    null
  )
  assert.equal(
    firstInsecureOAuthEndpoint('http://a.example.com/auth', 'https://a.example.com/token', ''),
    'authorization'
  )
  assert.equal(
    firstInsecureOAuthEndpoint('https://a.example.com/auth', 'http://a.example.com/token', ''),
    'token'
  )
  assert.equal(
    firstInsecureOAuthEndpoint(
      'https://a.example.com/auth',
      'https://a.example.com/token',
      'http://a.example.com/userinfo'
    ),
    'userinfo'
  )
  assert.equal(firstInsecureOAuthEndpoint('', '', ''), null)
})
