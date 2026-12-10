import { useCallback, useEffect, useRef, useState } from 'react'

/**
 * Runs `load` now and every `intervalMs` while the tab is visible. Returns the
 * latest result, the latest error, and a manual reload.
 */
export function usePoll<T>(load: () => Promise<T>, intervalMs: number, deps: unknown[]) {
  const [data, setData] = useState<T>()
  const [error, setError] = useState<string>()
  const loadRef = useRef(load)
  loadRef.current = load

  const reload = useCallback(async () => {
    try {
      setData(await loadRef.current())
      setError(undefined)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [])

  useEffect(() => {
    setData(undefined)
    void reload()
    if (intervalMs <= 0) return
    const id = setInterval(() => {
      if (document.visibilityState === 'visible') void reload()
    }, intervalMs)
    return () => clearInterval(id)
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reload, intervalMs, ...deps])

  return { data, error, reload }
}

/** Minimal hash routing: #/stacks/<name>, #/new, #/firewall and #/backups. */
export type Route = { page: 'stack'; name: string } | { page: 'new' } | { page: 'firewall' } | { page: 'backups' }

function parse(hash: string): Route {
  const m = hash.match(/^#\/stacks\/([a-z0-9-]+)/)
  if (m) return { page: 'stack', name: m[1] }
  if (hash === '#/new') return { page: 'new' }
  if (hash === '#/firewall') return { page: 'firewall' }
  if (hash === '#/backups') return { page: 'backups' }
  return { page: 'stack', name: 'root' }
}

export function useRoute(): Route {
  const [route, setRoute] = useState(() => parse(location.hash))
  useEffect(() => {
    const on = () => setRoute(parse(location.hash))
    window.addEventListener('hashchange', on)
    return () => window.removeEventListener('hashchange', on)
  }, [])
  return route
}

export const go = {
  stack: (name: string) => (location.hash = `#/stacks/${name}`),
  new: () => (location.hash = '#/new'),
}
