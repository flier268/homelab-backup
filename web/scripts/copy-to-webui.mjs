// Copies the built web app (dist/) to ../webui/dist, where `go build`
// embeds it (assets.go). Fails unless dist/index.html exists and the app
// loads nothing from another origin (the server's CSP would refuse it).
import { cp, readFile, rm, stat } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'

const dist = fileURLToPath(new URL('../dist/', import.meta.url))
const target = fileURLToPath(new URL('../../webui/dist/', import.meta.url))

const html = await readFile(`${dist}index.html`, 'utf8')
if (/<script(?![^>]*\bsrc=)[^>]*>\s*\S/i.test(html)) {
  throw new Error('dist/index.html contains an inline script; the CSP refuses it')
}
if (/(?:src|href)=["'](?:https?:)?\/\//i.test(html)) {
  throw new Error('dist/index.html references an external script or stylesheet')
}
if (!/<script[^>]+src=["']\/assets\//i.test(html)) {
  throw new Error('dist/index.html does not load its script from /assets/')
}
await stat(`${dist}assets`)

await rm(target, { recursive: true, force: true })
await cp(dist, target, { recursive: true })
console.log(`copied ${dist} to ${target}`)
