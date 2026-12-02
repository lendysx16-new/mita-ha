import assert from 'node:assert/strict'
import { readFileSync, readdirSync, writeFileSync } from 'node:fs'

const read = path => readFileSync(path, 'utf8')
const html = read('mita/web/admin.html')
const docker = read('mita/Dockerfile')
const compose = read('compose.yaml')
const backend = read('mita/helper/backend/server.go')
assert.ok(backend.includes('"/app/web"'))
assert.ok(docker.includes('COPY web/ /app/web/'))
assert.ok(docker.includes('COPY clients.json /app/clients.json'))
assert.ok(compose.includes('./mita/web:/app/web:ro'))
const router = read('mita/web/assets/router.mjs')
const assets = readdirSync('mita/web/assets').filter(path => path.endsWith('.mjs')).map(path => read('mita/web/assets/' + path)).join('')
for (const tag of ['mita-users', 'mita-user-detail', 'mita-traffic', 'mita-settings', 'mita-notifications']) {
  assert.ok(router.includes('<' + tag + ' '), tag)
  assert.ok(assets.includes(".define('" + tag + "')"), tag)
}
for (const tag of ['mita-sidebar', 'mita-topbar', 'mita-overview', 'mita-router-view', 'mita-confirm']) {
  assert.ok(html.includes('<' + tag + ' '), tag)
  assert.ok(assets.includes(".define('" + tag + "')"), tag)
}
for (const id of ['sidebarView', 'topbarView', 'overviewView', 'routerView', 'confirmDialog', 'msg']) {
  assert.ok(html.includes('id="' + id + '"'), id)
}
for (const id of ['usersView', 'userDetailView', 'devicesView', 'trafficView', 'outboundsView', 'routingView', 'notificationsView', 'settingsView']) {
  assert.ok(router.includes('id="' + id + '"'), id)
}
const script = html.match(/<script>([\s\S]*?)<\/script>/)
assert.ok(script, 'admin script missing')
writeFileSync('/tmp/mita-admin.js', script[1])
const sub = read('mita/subscription.html')
assert.ok(sub.includes('@@BOOTSTRAP_JSON@@'))
assert.ok(sub.includes('@@SUBSCRIPTION_MODULE_URL@@'))
assert.ok(sub.includes('id="subscriptionRoot"'))
assert.ok(!sub.includes('cdn.jsdelivr.net'))
assert.ok(sub.includes('type="module"'))
assert.ok(read('mita/web/assets/subscription.mjs').includes('id="installTitle"'))
const scripts = [...sub.matchAll(/<script>([\s\S]*?)<\/script>/g)]
assert.equal(scripts.length, 1)
writeFileSync('/tmp/mita-subscription.js', scripts[0][1].replace('@@BOOTSTRAP_JSON@@', '{}'))
