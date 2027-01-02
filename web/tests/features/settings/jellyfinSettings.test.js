import assert from 'node:assert/strict'
import test from 'node:test'
import { loadModules } from '../../helpers/modules.js'

test('parseJellyfinConfig normalizes defaults, booleans, ports, and LAN URLs', async (t) => {
  const [{ parseJellyfinConfig }] = await loadModules(t, ['features/settings/jellyfinConfig.js'])

  assert.deepEqual(parseJellyfinConfig(undefined), {
    enabled: false,
    port: 8096,
    running: false,
    error: '',
    lanUrls: [],
    username: 'admin',
  })

  assert.deepEqual(
    parseJellyfinConfig({
      jellyfin_enabled: 'true',
      jellyfin_port: '9096',
      jellyfin_running: '1',
      jellyfin_error: '  port busy ',
      jellyfin_lan_urls: JSON.stringify(['http://192.168.1.10:9096', '', 123]),
      jellyfin_username: 'admin',
    }),
    {
      enabled: true,
      port: 9096,
      running: true,
      error: 'port busy',
      lanUrls: ['http://192.168.1.10:9096'],
      username: 'admin',
    }
  )

  assert.equal(parseJellyfinConfig({ jellyfin_port: '99999' }).port, 8096)
  assert.deepEqual(parseJellyfinConfig({ jellyfin_lan_urls: '{bad json' }).lanUrls, [])
})

test('validateJellyfinPort accepts 1-65535 and rejects invalid values', async (t) => {
  const [{ validateJellyfinPort }] = await loadModules(t, ['features/settings/jellyfinConfig.js'])

  assert.deepEqual(validateJellyfinPort('8096'), { ok: true, port: 8096 })
  assert.deepEqual(validateJellyfinPort(' 1 '), { ok: true, port: 1 })
  assert.deepEqual(validateJellyfinPort('65535'), { ok: true, port: 65535 })
  assert.equal(validateJellyfinPort('').ok, false)
  assert.equal(validateJellyfinPort('0').ok, false)
  assert.equal(validateJellyfinPort('65536').ok, false)
  assert.equal(validateJellyfinPort('8096abc').ok, false)
  assert.equal(validateJellyfinPort('-1').ok, false)
})
