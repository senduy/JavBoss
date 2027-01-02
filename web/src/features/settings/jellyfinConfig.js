import { configFlag } from '@/utils/config'
import { zh } from '@/utils/i18n'

export const DEFAULT_JELLYFIN_PORT = 8096
export const DEFAULT_JELLYFIN_USERNAME = 'admin'

export function parseJellyfinConfig(config) {
  const rawPort = Number.parseInt(config?.jellyfin_port, 10)
  const port =
    Number.isInteger(rawPort) && rawPort >= 1 && rawPort <= 65535 ? rawPort : DEFAULT_JELLYFIN_PORT
  let lanUrls = []
  if (typeof config?.jellyfin_lan_urls === 'string' && config.jellyfin_lan_urls.trim()) {
    try {
      const parsed = JSON.parse(config.jellyfin_lan_urls)
      if (Array.isArray(parsed)) {
        lanUrls = parsed.filter((item) => typeof item === 'string' && item.trim() !== '')
      }
    } catch {
      lanUrls = []
    }
  } else if (Array.isArray(config?.jellyfin_lan_urls)) {
    lanUrls = config.jellyfin_lan_urls.filter(
      (item) => typeof item === 'string' && item.trim() !== ''
    )
  }

  return {
    enabled: configFlag(config?.jellyfin_enabled),
    port,
    running: configFlag(config?.jellyfin_running),
    error: typeof config?.jellyfin_error === 'string' ? config.jellyfin_error.trim() : '',
    lanUrls,
    username:
      typeof config?.jellyfin_username === 'string' && config.jellyfin_username.trim()
        ? config.jellyfin_username.trim()
        : DEFAULT_JELLYFIN_USERNAME,
  }
}

export function validateJellyfinPort(value) {
  const trimmed = String(value ?? '').trim()
  if (!/^\d+$/.test(trimmed)) {
    return {
      ok: false,
      error: zh('请输入 1-65535 之间的端口号', 'Enter a port between 1 and 65535'),
    }
  }
  const port = Number.parseInt(trimmed, 10)
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    return { ok: false, error: zh('端口必须在 1-65535 之间', 'Port must be between 1 and 65535') }
  }
  return { ok: true, port }
}
