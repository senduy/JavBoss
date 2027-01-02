import assert from 'node:assert/strict'
import test from 'node:test'
import { browserUnavailable, openBrowser } from '../../helpers/browser.js'

test(
  'web player persists volume across close, reopen, playlist switch, reload, and mute-level zero',
  { skip: browserUnavailable, timeout: 60000 },
  async (t) => {
    const { origin, command, evaluate, waitFor, reloadPage } = await openBrowser(t, {
      cacheDir: 'node_modules/.vite-volume-persistence-test',
      chromeArgs: ['--autoplay-policy=no-user-gesture-required'],
    })
    const installMedia = async () => {
      await waitFor(`document.querySelector('#root > button')`)
      await evaluate(`{
        const wav = new Uint8Array(44 + 8000 * 60).fill(128);
        const header = new DataView(wav.buffer);
        const text = (at, value) => [...value].forEach((letter, i) => wav[at + i] = letter.charCodeAt(0));
        text(0, 'RIFF'); header.setUint32(4, wav.length - 8, true); text(8, 'WAVEfmt ');
        header.setUint32(16, 16, true); header.setUint16(20, 1, true); header.setUint16(22, 1, true);
        header.setUint32(24, 8000, true); header.setUint32(28, 8000, true);
        header.setUint16(32, 1, true); header.setUint16(34, 8, true);
        text(36, 'data'); header.setUint32(40, wav.length - 44, true);
        const mediaURL = URL.createObjectURL(new Blob([wav], {type:'audio/wav'}));
        window.fetch = async (input) => {
          const url = new URL(input, location.origin);
          if (url.pathname.endsWith('/streams')) return Response.json({location_id: Number(url.pathname.split('/')[2]) + 10,
            preferred_kind:'direct', sources:[{kind:'direct',src:mediaURL,mime_type:'audio/wav'}]});
          return Response.json({session_id:'test'});
        };
      }`)
    }
    const player = `document.querySelector('.video-js')?.player`
    const ready = `${player}?.readyState() > 0 && !document.querySelector('[data-player-loading]')`
    const open = async () => {
      await evaluate(`document.querySelector('#root > button').click()`)
      await waitFor(ready)
      await evaluate(`${player}.pause()`)
    }
    const close = async () => {
      await evaluate(`document.querySelector('button[aria-label="Close"]').click()`)
      await waitFor(`!${player}`)
    }
    const press = async (key) => {
      await command('Input.dispatchKeyEvent', { type: 'keyDown', key })
      await command('Input.dispatchKeyEvent', { type: 'keyUp', key })
    }

    await command('Page.navigate', { url: `${origin}/tests/fixtures/playerWindow.html` })
    await installMedia()

    // 1. Set volume to 0.35, close player, verify localStorage is not overwritten with '1'.
    await open()
    await evaluate(`${player}.volume(0.35)`)
    await waitFor(`localStorage.getItem('javboss.player.volume') === '0.35'`)
    await close()
    assert.equal(await evaluate(`localStorage.getItem('javboss.player.volume')`), '0.35')

    // 2. Reopen player and verify volume and ARIA slider value are restored.
    await open()
    assert.equal(await evaluate(`${player}.volume()`), 0.35)
    assert.equal(
      await evaluate(`document.querySelector('.vjs-volume-bar').getAttribute('aria-valuenow')`),
      '35'
    )

    // 3. Adjust volume via hotkey 'q' (-5%), switch playlist item, close, verify persisted value.
    await press('q')
    await waitFor(`Math.abs(Number(localStorage.getItem('javboss.player.volume')) - 0.3) < 1e-6`)
    await evaluate(`document.querySelectorAll('.player-playlist-item')[1].click()`)
    await waitFor(
      `${ready} && document.querySelector('.player-window h2').textContent === 'Second video'`
    )
    await close()
    assert.ok(
      await evaluate(`Math.abs(Number(localStorage.getItem('javboss.player.volume')) - 0.3) < 1e-6`)
    )

    // 4. Reload page, reopen player, and verify restored volume.
    await reloadPage()
    await installMedia()
    await open()
    assert.ok(await evaluate(`Math.abs(${player}.volume() - 0.3) < 1e-6`))

    // 5. Set volume to 0, close, verify localStorage keeps '0', reopen and verify volume is 0.
    await evaluate(`${player}.volume(0)`)
    await waitFor(`localStorage.getItem('javboss.player.volume') === '0'`)
    await close()
    assert.equal(await evaluate(`localStorage.getItem('javboss.player.volume')`), '0')
    await open()
    assert.equal(await evaluate(`${player}.volume()`), 0)

    // 6. Close while actively playing (without pausing first), verify volume and mute persist.
    await evaluate(`${player}.muted(false); ${player}.volume(0.25); ${player}.play()`)
    await waitFor(
      `!${player}.paused() && localStorage.getItem('javboss.player.volume') === '0.25' && localStorage.getItem('javboss.player.muted') === 'false'`
    )
    await close()
    assert.equal(await evaluate(`localStorage.getItem('javboss.player.volume')`), '0.25')
    assert.equal(await evaluate(`localStorage.getItem('javboss.player.muted')`), 'false')
    await open()
    assert.equal(await evaluate(`${player}.volume()`), 0.25)
    assert.equal(await evaluate(`${player}.muted()`), false)

    // 7. Mute via speaker toggle at 100% volume, close, and reopen keeping muted state.
    await evaluate(`${player}.volume(1)`)
    await waitFor(`localStorage.getItem('javboss.player.volume') === '1'`)
    await evaluate(`document.querySelector('.vjs-mute-control').click()`)
    await waitFor(`localStorage.getItem('javboss.player.muted') === 'true'`)
    assert.equal(
      await evaluate(`document.querySelector('.vjs-volume-bar').getAttribute('aria-valuenow')`),
      '0'
    )
    await close()
    assert.equal(await evaluate(`localStorage.getItem('javboss.player.muted')`), 'true')
    await open()
    assert.equal(await evaluate(`${player}.muted()`), true)
    assert.equal(await evaluate(`${player}.volume()`), 1)
    assert.equal(
      await evaluate(`document.querySelector('.vjs-volume-bar').getAttribute('aria-valuenow')`),
      '0'
    )

    // 8. Adjusting volume via hotkey while muted unmutes cleanly.
    await press('q')
    await waitFor(
      `localStorage.getItem('javboss.player.muted') === 'false' && Math.abs(Number(localStorage.getItem('javboss.player.volume')) - 0.95) < 1e-6`
    )
    assert.equal(await evaluate(`${player}.muted()`), false)

    // 9. Close and ensure no runtime errors occurred.
    await close()
    assert.deepEqual(await evaluate('window.appErrors'), [])
  }
)
