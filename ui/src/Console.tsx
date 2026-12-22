import { useEffect, useRef, useState } from 'react'
import { FitAddon } from '@xterm/addon-fit'
import { Terminal } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'
import { api, problem } from './api/client'
import { Callout, ErrorText, Hint } from '@/components/bits'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

/** Input goes to the server in pieces no larger than this; it refuses messages over 64 KiB. */
const CHUNK = 16 << 10

type Phase =
  | { kind: 'form'; error?: string }
  | { kind: 'connecting' }
  | { kind: 'open' }
  | { kind: 'ended'; message: string; failed: boolean }

/**
 * A terminal in one container, over the console WebSocket. Only the fit addon
 * is loaded (no clipboard or link addon) and hyperlinks are inert, so output
 * from the container cannot write the clipboard or send the operator anywhere. Closing it, or leaving the page, ends
 * everything started in it.
 */
export default function ConsolePanel(props: { stack: string; container: string; service: string; onClose: () => void }) {
  const [command, setCommand] = useState('')
  const [phase, setPhase] = useState<Phase>({ kind: 'form' })
  const [attempt, setAttempt] = useState(0)
  const [noCleanup, setNoCleanup] = useState(false)
  const host = useRef<HTMLDivElement>(null)
  const socket = useRef<WebSocket | null>(null)

  useEffect(() => {
    if (attempt === 0 || !host.current) return
    const el = host.current
    let cancelled = false
    const css = getComputedStyle(document.documentElement)
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: '"JetBrains Mono", ui-monospace, monospace',
      fontSize: 13,
      scrollback: 5000,
      // xterm makes OSC 8 hyperlinks in the output clickable by default, after
      // a confirm(). Container output must not be able to send the operator
      // anywhere, so links do nothing.
      linkHandler: { activate: () => {} },
      theme: {
        background: css.getPropertyValue('--console').trim() || '#0a0f14',
        foreground: css.getPropertyValue('--console-foreground').trim() || '#cfd8e2',
      },
    })
    const fit = new FitAddon()
    term.loadAddon(fit)
    const observer = new ResizeObserver(() => fit.fit())

    async function start() {
      await document.fonts.load('13px "JetBrains Mono"').catch(() => undefined)
      if (cancelled) return
      term.open(el)
      fit.fit()
      observer.observe(el)

      const { data, error } = await api.POST('/api/stacks/{name}/console', {
        params: { path: { name: props.stack } },
        body: { container: props.container, command: command.trim() || undefined, cols: term.cols, rows: term.rows },
      })
      if (cancelled) return
      if (error) return setPhase({ kind: 'form', error: problem(error) })
      setNoCleanup(!data.cleanup)

      const scheme = location.protocol === 'https:' ? 'wss:' : 'ws:'
      const ws = new WebSocket(`${scheme}//${location.host}/api/console`, ['komposer-console', `ticket.${data.ticket}`])
      ws.binaryType = 'arraybuffer'
      socket.current = ws
      let ended = false
      const end = (message: string, failed: boolean) => {
        if (ended) return
        ended = true
        setPhase({ kind: 'ended', message, failed })
      }
      const send = (bytes: Uint8Array<ArrayBuffer>) => {
        if (ws.readyState !== WebSocket.OPEN) return
        for (let i = 0; i < bytes.length; i += CHUNK) ws.send(bytes.subarray(i, i + CHUNK))
      }
      const encoder = new TextEncoder()
      term.onData((d) => send(encoder.encode(d)))
      term.onBinary((d) => send(Uint8Array.from(d, (c) => c.charCodeAt(0) & 0xff)))
      term.onResize(({ cols, rows }) => {
        if (ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type: 'resize', cols, rows }))
      })

      ws.onopen = () => {
        setPhase({ kind: 'open' })
        term.focus()
      }
      ws.onmessage = (ev) => {
        if (typeof ev.data !== 'string') return term.write(new Uint8Array(ev.data as ArrayBuffer))
        const msg = JSON.parse(ev.data) as { type: string; code?: number; message?: string }
        if (msg.type === 'exit') end(`Exited with code ${msg.code ?? 0}.`, (msg.code ?? 0) !== 0)
        if (msg.type === 'error') end(msg.message ?? 'The console stopped.', true)
      }
      ws.onclose = (ev) => {
        if (ev.code === 1006 && !ended) end('Could not connect to the console, or the connection was lost.', true)
        else end('The console closed.', false)
      }
    }
    void start()

    return () => {
      cancelled = true
      observer.disconnect()
      socket.current?.close(1000)
      socket.current = null
      term.dispose()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [attempt])

  function open() {
    setNoCleanup(false)
    setPhase({ kind: 'connecting' })
    setAttempt((n) => n + 1)
  }

  const showTerminal = phase.kind !== 'form'
  return (
    <section aria-label={`Console in ${props.container}`} className="mb-4 rounded-md border border-l-4 border-l-rail bg-card px-4 pt-3 pb-4">
      <header className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <strong>
          Console <span className="font-normal text-muted-foreground">· {props.service}</span>{' '}
          <code className="font-normal">{props.container}</code>
        </strong>
        <div className="flex gap-2">
          {phase.kind === 'ended' && (
            <Button size="sm" variant="outline" onClick={() => setPhase({ kind: 'form' })}>
              Open again
            </Button>
          )}
          <Button size="sm" variant="ghost" className="text-muted-foreground" onClick={props.onClose}>
            Close
          </Button>
        </div>
      </header>

      {phase.kind === 'form' && (
        <form
          className="grid gap-2"
          onSubmit={(e) => {
            e.preventDefault()
            open()
          }}
        >
          <Label htmlFor="console-command">Command</Label>
          <div className="flex flex-wrap gap-2">
            <Input
              id="console-command"
              className="min-w-64 flex-1 font-mono"
              spellCheck={false}
              autoComplete="off"
              value={command}
              onChange={(e) => setCommand(e.target.value)}
              placeholder='Leave empty for a shell, or e.g. psql -U "$POSTGRES_USER" "$POSTGRES_DB"'
            />
            <Button type="submit">Open</Button>
          </div>
          <Hint className="mt-0">
            Runs in the container like <code>docker exec -it</code>. Closing the console stops everything started in
            it. It closes after 30 minutes without input.
          </Hint>
          {phase.error && <ErrorText className="first-letter:uppercase">{phase.error}</ErrorText>}
        </form>
      )}

      {showTerminal && (
        <>
          {noCleanup && (
            <Callout tone="warn" className="mb-2">
              This container has no shell, so komposer can’t stop the command if you close the console. It runs until
              it finishes.
            </Callout>
          )}
          <div ref={host} className="h-[28rem] overflow-hidden rounded-md bg-console p-2" />
          <p
            role="status"
            className={
              phase.kind === 'ended' && phase.failed ? 'mt-2 text-destructive' : 'mt-2 text-[0.8rem] text-muted-foreground'
            }
          >
            {phase.kind === 'connecting' && 'Connecting…'}
            {phase.kind === 'open' && 'Connected.'}
            {phase.kind === 'ended' && phase.message}
          </p>
        </>
      )}
    </section>
  )
}
