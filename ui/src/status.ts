/** Collapses docker compose's status string, e.g. "running(2), exited(1)". */
export type Health = 'running' | 'partial' | 'stopped' | 'absent'

export function health(status: string): Health {
  if (!status) return 'absent'
  const running = /running/.test(status)
  const other = /(exited|paused|restarting|dead|created)/.test(status)
  if (running && other) return 'partial'
  if (running) return 'running'
  return 'stopped'
}

export const healthLabel: Record<Health, string> = {
  running: 'Running',
  partial: 'Partly running',
  stopped: 'Stopped',
  absent: 'Not deployed',
}
