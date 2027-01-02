import { useEffect, useState } from 'react'
import { Switch } from '@mui/material'
import ContentCopyOutlinedIcon from '@mui/icons-material/ContentCopyOutlined'
import CheckRoundedIcon from '@mui/icons-material/CheckRounded'
import {
  DEFAULT_JELLYFIN_PORT,
  DEFAULT_JELLYFIN_USERNAME,
  validateJellyfinPort,
} from '@/features/settings/jellyfinConfig'
import { getErrorMessage } from '@/utils/errors'
import { zh } from '@/utils/i18n'

async function copyText(value) {
  if (navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(value)
      return
    } catch {
      // Plain HTTP LAN origins may deny navigator.clipboard; fall back to textarea copy.
    }
  }
  const textarea = document.createElement('textarea')
  textarea.value = value
  textarea.setAttribute('readonly', '')
  textarea.style.position = 'fixed'
  textarea.style.top = '-9999px'
  textarea.style.opacity = '0'
  document.body.appendChild(textarea)
  textarea.select()
  const copied = document.execCommand('copy')
  textarea.remove()
  if (!copied) {
    throw new Error(zh('复制失败，请手动选择复制', 'Copy failed; select and copy manually'))
  }
}

export default function JellyfinSettings({
  jellyfinEnabled = false,
  jellyfinPort = DEFAULT_JELLYFIN_PORT,
  jellyfinRunning = false,
  jellyfinError = '',
  jellyfinLanUrls = [],
  jellyfinUsername = DEFAULT_JELLYFIN_USERNAME,
  onSaveJellyfinSettings,
  onToast,
}) {
  const [optimisticEnabled, setOptimisticEnabled] = useState(null)
  const [savingToggle, setSavingToggle] = useState(false)
  const [toggleError, setToggleError] = useState('')
  const [editingPort, setEditingPort] = useState(false)
  const [portInput, setPortInput] = useState('')
  const [savingPort, setSavingPort] = useState(false)
  const [portError, setPortError] = useState('')
  const [copiedUrl, setCopiedUrl] = useState('')

  const displayedEnabled = optimisticEnabled ?? jellyfinEnabled

  useEffect(() => {
    if (!copiedUrl) return undefined
    const timer = window.setTimeout(() => {
      setCopiedUrl('')
    }, 2000)
    return () => window.clearTimeout(timer)
  }, [copiedUrl])

  const handleToggle = async (nextEnabled) => {
    if (savingToggle || !onSaveJellyfinSettings) return
    setOptimisticEnabled(nextEnabled)
    setToggleError('')
    setSavingToggle(true)
    try {
      await onSaveJellyfinSettings({ jellyfin_enabled: nextEnabled })
    } catch (err) {
      setToggleError(getErrorMessage(err))
    } finally {
      setOptimisticEnabled(null)
      setSavingToggle(false)
    }
  }

  const startEditingPort = () => {
    setPortInput(String(jellyfinPort || DEFAULT_JELLYFIN_PORT))
    setPortError('')
    setEditingPort(true)
  }

  const handleSavePort = async () => {
    if (savingPort || !onSaveJellyfinSettings) return
    const result = validateJellyfinPort(portInput)
    if (!result.ok) {
      setPortError(result.error)
      return
    }
    if (result.port === jellyfinPort) {
      setEditingPort(false)
      setPortError('')
      return
    }
    setSavingPort(true)
    setPortError('')
    try {
      await onSaveJellyfinSettings({ jellyfin_port: result.port })
      setEditingPort(false)
      onToast?.(zh('Jellyfin 服务端口已更新', 'Jellyfin server port updated'), 3000)
    } catch (err) {
      setPortError(getErrorMessage(err))
    } finally {
      setSavingPort(false)
    }
  }

  const handleCopy = async (url) => {
    try {
      await copyText(url)
      setCopiedUrl(url)
      onToast?.(zh('已复制服务地址', 'Server URL copied'), 2000)
    } catch (err) {
      onToast?.(getErrorMessage(err), 3000)
    }
  }

  return (
    <section className="rounded-2xl border border-zinc-200 bg-white p-5 shadow-sm dark:border-ui-border dark:bg-ui-surface">
      <div className="flex items-start justify-between gap-4">
        <div className="min-w-0">
          <h4
            id="jellyfin-service-title"
            className="text-sm font-semibold text-zinc-800 dark:text-ui-text"
          >
            {zh('Jellyfin 兼容服务（VR / 外部播放器）', 'Jellyfin Server (VR / External Players)')}
          </h4>
          <p
            id="jellyfin-service-description"
            className="mt-1 text-[13px] text-zinc-500 dark:text-ui-faint"
          >
            {zh(
              '开启后，SKYBOX VR（v2.x）、4XVR、Infuse 等客户端可通过局域网浏览海报墙、加载本地字幕并原画直连播放。服务保持只读，不会修改视频文件。',
              'Expose a read-only Jellyfin-compatible endpoint over LAN for clients such as SKYBOX VR (v2.x), 4XVR, and Infuse to browse posters, load local subtitles, and direct-play original files.'
            )}
          </p>
        </div>
        <Switch
          size="small"
          checked={displayedEnabled}
          onChange={(_, checked) => handleToggle(checked)}
          disabled={savingToggle || !onSaveJellyfinSettings}
          inputProps={{
            role: 'switch',
            'aria-labelledby': 'jellyfin-service-title',
            'aria-describedby': 'jellyfin-service-description',
          }}
        />
      </div>

      {toggleError && (
        <div className="mt-3 text-xs text-red-600 dark:text-red-300" role="alert">
          {toggleError}
        </div>
      )}

      <div className="mt-4 space-y-3 rounded-2xl bg-zinc-50 px-4 py-3 dark:bg-ui-canvas">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex flex-wrap items-center gap-2 text-[13px] text-zinc-700 dark:text-ui-secondary">
            <span className="font-medium">{zh('服务端口', 'Port')}</span>
            {editingPort ? (
              <input
                type="text"
                inputMode="numeric"
                value={portInput}
                onChange={(e) => {
                  setPortInput(e.target.value)
                  setPortError('')
                }}
                onKeyDown={(e) => {
                  if (e.key === 'Enter') {
                    e.preventDefault()
                    handleSavePort()
                  }
                  if (e.key === 'Escape') {
                    e.preventDefault()
                    e.stopPropagation()
                    setEditingPort(false)
                    setPortError('')
                  }
                }}
                disabled={savingPort}
                placeholder={String(DEFAULT_JELLYFIN_PORT)}
                aria-label={zh('Jellyfin 服务端口', 'Jellyfin server port')}
                className="form-field h-[34px] w-28 rounded-xl border border-zinc-200 bg-white px-2.5 text-[13px]"
              />
            ) : (
              <span className="font-mono text-[13px] text-zinc-900 dark:text-ui-text">
                {jellyfinPort}
              </span>
            )}
          </div>
          {editingPort ? (
            <div className="flex items-center gap-2">
              <button
                type="button"
                onClick={() => {
                  setEditingPort(false)
                  setPortError('')
                }}
                disabled={savingPort}
                className="h-[30px] rounded-xl border border-zinc-200 bg-white px-3 text-xs text-zinc-700 hover:bg-zinc-50 dark:border-ui-border dark:bg-ui-surface dark:text-ui-secondary dark:hover:bg-ui-hover"
              >
                {zh('取消', 'Cancel')}
              </button>
              <button
                type="button"
                onClick={handleSavePort}
                disabled={savingPort}
                className="h-[30px] rounded-xl bg-ui-primary px-3 text-xs text-white disabled:opacity-60"
              >
                {savingPort ? zh('保存中…', 'Saving...') : zh('保存', 'Save')}
              </button>
            </div>
          ) : (
            <button
              type="button"
              onClick={startEditingPort}
              disabled={!onSaveJellyfinSettings}
              className="h-[30px] rounded-xl border border-zinc-200 bg-white px-3 text-xs text-zinc-700 hover:bg-zinc-50 dark:border-ui-border dark:bg-ui-surface dark:text-ui-secondary dark:hover:bg-ui-hover"
            >
              {zh('修改', 'Edit')}
            </button>
          )}
        </div>

        {portError && (
          <div className="text-xs text-red-600 dark:text-red-300" role="alert">
            {portError}
          </div>
        )}

        {displayedEnabled && (
          <div className="space-y-2 border-t border-zinc-200 pt-3 dark:border-ui-border">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <span
                className={`inline-flex items-center gap-1.5 rounded-full px-2.5 py-0.5 font-medium ${
                  jellyfinRunning
                    ? 'bg-emerald-50 text-emerald-700 dark:bg-emerald-950/50 dark:text-emerald-300'
                    : 'bg-amber-50 text-amber-700 dark:bg-amber-950/50 dark:text-amber-300'
                }`}
              >
                <span
                  className={`h-1.5 w-1.5 rounded-full ${jellyfinRunning ? 'bg-emerald-500' : 'bg-amber-500'}`}
                />
                {jellyfinRunning ? zh('运行中', 'Running') : zh('未运行', 'Not running')}
              </span>
              <span className="text-zinc-500 dark:text-ui-faint">
                {zh(
                  `用户名：${jellyfinUsername} · 密码：与 JavBoss 登录密码一致`,
                  `Username: ${jellyfinUsername} · Password: same as JavBoss login`
                )}
              </span>
            </div>

            {jellyfinError && (
              <div className="text-xs text-red-600 dark:text-red-300" role="alert">
                {jellyfinError}
              </div>
            )}

            {jellyfinLanUrls.length > 0 ? (
              <div className="space-y-1.5">
                {jellyfinLanUrls.map((url) => (
                  <div
                    key={url}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-xl border border-zinc-200 bg-white px-3 py-1.5 dark:border-ui-border dark:bg-ui-surface"
                  >
                    <code className="break-all text-xs text-zinc-800 dark:text-ui-text">{url}</code>
                    <button
                      type="button"
                      onClick={() => handleCopy(url)}
                      className="inline-flex h-[28px] items-center gap-1 rounded-lg border border-zinc-200 bg-white px-2.5 text-xs text-zinc-700 hover:bg-zinc-50 dark:border-ui-border dark:bg-ui-surface dark:text-ui-secondary dark:hover:bg-ui-hover"
                    >
                      {copiedUrl === url ? (
                        <>
                          <CheckRoundedIcon sx={{ fontSize: 16 }} />
                          <span>{zh('已复制', 'Copied')}</span>
                        </>
                      ) : (
                        <>
                          <ContentCopyOutlinedIcon sx={{ fontSize: 16 }} />
                          <span>{zh('复制', 'Copy')}</span>
                        </>
                      )}
                    </button>
                  </div>
                ))}
              </div>
            ) : (
              <p className="text-xs text-zinc-500 dark:text-ui-faint">
                {zh(
                  `未检测到局域网 IPv4 地址，请手动使用 http://<本机IP>:${jellyfinPort} 连接。`,
                  `No LAN IPv4 address detected. Connect manually via http://<host-ip>:${jellyfinPort}.`
                )}
              </p>
            )}
          </div>
        )}
      </div>
    </section>
  )
}
