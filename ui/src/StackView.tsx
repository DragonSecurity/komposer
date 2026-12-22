import { lazy, Suspense, useEffect, useState } from 'react'
import { api, problem, type Action, type Operation, type StackDetail } from './api/client'
import { go, usePoll } from './hooks'
import { StackFiles } from './StackFiles'
import { Callout, ConsoleOutput, DataTable, editorClass, Empty, ErrorText, Junction, PageHeader } from '@/components/bits'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from '@/components/ui/alert-dialog'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'

// xterm is only downloaded when a console opens.
const ConsolePanel = lazy(() => import('./Console'))

type Tab = 'compose' | 'env' | 'files' | 'containers' | 'logs' | 'history'

const TABS: { id: Tab; label: string }[] = [
  { id: 'compose', label: 'Compose' },
  { id: 'env', label: 'Environment' },
  { id: 'files', label: 'Files' },
  { id: 'containers', label: 'Containers' },
  { id: 'logs', label: 'Logs' },
  { id: 'history', label: 'History' },
]

const ACTIONS: { id: Action; label: string; title: string }[] = [
  { id: 'up', label: 'Up', title: 'Create or update containers to match the saved files' },
  { id: 'pull', label: 'Pull', title: 'Pull newer images (run Up afterwards to use them)' },
  { id: 'restart', label: 'Restart', title: 'Restart the running containers' },
  { id: 'down', label: 'Down', title: 'Stop and remove containers; volumes are kept' },
]

export function StackView({ name, onChanged }: { name: string; onChanged: () => void }) {
  const [tab, setTab] = useState<Tab>('compose')
  const [opId, setOpId] = useState<number>()
  const [actionError, setActionError] = useState<string>()
  const [consoleFor, setConsoleFor] = useState<{ container: string; service: string }>()

  const stack = usePoll(
    async () => {
      const { data, error } = await api.GET('/api/stacks/{name}', { params: { path: { name } } })
      if (error) throw new Error(problem(error))
      return data
    },
    0,
    [name],
  )

  async function run(action: Action) {
    setActionError(undefined)
    const { data, error } = await api.POST('/api/stacks/{name}/actions/{action}', {
      params: { path: { name, action } },
    })
    if (error) return setActionError(problem(error))
    setOpId(data.id)
  }

  async function remove() {
    const { error } = await api.DELETE('/api/stacks/{name}', { params: { path: { name } } })
    if (error) return setActionError(problem(error))
    onChanged()
    go.stack('root')
  }

  if (stack.error) {
    return (
      <div>
        <PageHeader title={name} />
        <ErrorText>{stack.error}</ErrorText>
      </div>
    )
  }
  const s = stack.data
  if (!s) return <div aria-busy="true" />

  return (
    <div>
      <PageHeader
        title={
          <span className="flex flex-wrap items-baseline gap-3.5">
            {s.name}
            {s.root && (
              <Badge variant="outline" className="border-[1.5px] border-rail text-rail">
                Root stack
              </Badge>
            )}
          </span>
        }
        lede={s.description || undefined}
      >
        <p className="mt-2.5 text-[0.8rem] text-muted-foreground">
          Compose project <code>{s.project}</code>
        </p>
      </PageHeader>

      <div className="my-4 flex flex-wrap items-center gap-2" role="toolbar" aria-label="Stack actions">
        {ACTIONS.map((a) => (
          <Button
            key={a.id}
            variant={a.id === 'up' ? 'default' : 'outline'}
            title={a.title}
            onClick={() => run(a.id)}
          >
            {a.label}
          </Button>
        ))}
        {!s.root && (
          <AlertDialog>
            <AlertDialogTrigger asChild>
              <Button variant="outline" className="ml-auto text-destructive hover:text-destructive">
                Delete stack
              </Button>
            </AlertDialogTrigger>
            <AlertDialogContent>
              <AlertDialogHeader>
                <AlertDialogTitle>Delete the stack “{name}”?</AlertDialogTitle>
                <AlertDialogDescription>
                  This removes its folder: compose.yaml, .env, everything under Files, and any data
                  containers keep there. It can’t be undone.
                  Komposer refuses while the stack still has containers, so run Down first.
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel>Keep it</AlertDialogCancel>
                <AlertDialogAction variant="destructive" onClick={remove}>
                  Delete stack
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        )}
      </div>
      {actionError && <ErrorText>{actionError}</ErrorText>}

      {opId !== undefined && (
        <OperationPanel id={opId} onClose={() => setOpId(undefined)} onFinished={onChanged} />
      )}

      {consoleFor && (
        <Suspense fallback={<div aria-busy="true" className="mb-4 h-12" />}>
          <ConsolePanel
            key={consoleFor.container}
            stack={name}
            container={consoleFor.container}
            service={consoleFor.service}
            onClose={() => setConsoleFor(undefined)}
          />
        </Suspense>
      )}

      <Tabs value={tab} onValueChange={(v) => setTab(v as Tab)} className="mt-8 gap-0">
        <TabsList variant="line" className="h-auto w-full justify-start gap-4 overflow-x-auto border-b p-0 pb-1 -ml-1">
          {TABS.map((t) => (
            <TabsTrigger key={t.id} value={t.id} className="flex-none px-1 font-semibold after:bg-rail">
              {t.label}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="compose" className="pt-5">
          <FileEditor stack={s} field="compose" label="compose.yaml" onSaved={stack.reload} />
        </TabsContent>
        <TabsContent value="env" className="pt-5">
          <FileEditor stack={s} field="env" label=".env" onSaved={stack.reload} />
        </TabsContent>
        <TabsContent value="files" className="pt-5">
          <StackFiles name={name} />
        </TabsContent>
        <TabsContent value="containers" className="pt-5">
          <Containers name={name} consoleOpen={!!consoleFor} onConsole={setConsoleFor} />
        </TabsContent>
        <TabsContent value="logs" className="pt-5">
          <Logs name={name} />
        </TabsContent>
        <TabsContent value="history" className="pt-5">
          <History name={name} onOpen={setOpId} />
        </TabsContent>
      </Tabs>
    </div>
  )
}

function FileEditor(props: {
  stack: StackDetail
  field: 'compose' | 'env'
  label: string
  onSaved: () => void
}) {
  const saved = props.stack[props.field]
  const [text, setText] = useState(saved)
  const [msg, setMsg] = useState<{ kind: 'ok' | 'error'; text: string }>()
  const [warnings, setWarnings] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  useEffect(() => setText(saved), [saved])
  const dirty = text !== saved

  async function save() {
    setBusy(true)
    const { error } = await api.PUT('/api/stacks/{name}', {
      params: { path: { name: props.stack.name } },
      body: { [props.field]: text },
    })
    setBusy(false)
    if (error) return setMsg({ kind: 'error', text: problem(error) })
    setMsg({ kind: 'ok', text: 'Saved. Run Up to apply.' })
    setWarnings([])
    props.onSaved()
  }

  async function validate() {
    setBusy(true)
    const { data, error } = await api.POST('/api/stacks/{name}/validate', {
      params: { path: { name: props.stack.name } },
    })
    setBusy(false)
    if (error) return setMsg({ kind: 'error', text: problem(error) })
    setWarnings(data.warnings)
    setMsg(
      data.valid
        ? {
            kind: 'ok',
            text: data.warnings.length
              ? 'Valid, with warnings to check before you run Up.'
              : 'The saved files are valid.',
          }
        : { kind: 'error', text: data.error ?? 'Invalid' },
    )
  }

  return (
    <div>
      <Label htmlFor={`edit-${props.field}`} className="mb-1.5">
        {props.label}
        {dirty && <span className="font-normal text-partial">Unsaved</span>}
      </Label>
      <Textarea
        id={`edit-${props.field}`}
        className={editorClass}
        spellCheck={false}
        value={text}
        onChange={(e) => setText(e.target.value)}
        rows={22}
        placeholder={props.field === 'env' ? 'KEY=value' : undefined}
      />
      <div className="my-4 flex flex-wrap items-center gap-2">
        <Button disabled={!dirty || busy} onClick={save}>
          Save
        </Button>
        {props.field === 'compose' && (
          <Button
            variant="outline"
            disabled={busy || dirty}
            onClick={validate}
            title={dirty ? 'Save first: validation checks the saved files' : undefined}
          >
            Validate
          </Button>
        )}
        {dirty && (
          <Button variant="ghost" className="text-muted-foreground" onClick={() => setText(saved)}>
            Discard changes
          </Button>
        )}
        {msg && (
          <span className={msg.kind === 'ok' ? 'text-running' : 'text-destructive'}>{msg.text}</span>
        )}
      </div>
      {warnings.length > 0 && (
        <ul className="mt-2 mb-4 grid list-none gap-1.5 p-0">
          {warnings.map((w) => (
            <li key={w}>
              <Callout tone="warn">{w}</Callout>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}

function Containers(props: {
  name: string
  consoleOpen: boolean
  onConsole: (c: { container: string; service: string }) => void
}) {
  const { name } = props
  const { data, error } = usePoll(
    async () => {
      const r = await api.GET('/api/stacks/{name}/containers', { params: { path: { name } } })
      if (r.error) throw new Error(problem(r.error))
      return r.data.containers
    },
    5000,
    [name],
  )
  if (error) return <ErrorText>{error}</ErrorText>
  if (!data) return null
  if (data.length === 0) return <Empty>No containers. Run Up to start this stack.</Empty>
  return (
    <DataTable>
      <TableHeader>
        <TableRow>
          <TableHead>Service</TableHead>
          <TableHead>State</TableHead>
          <TableHead>Image</TableHead>
          <TableHead>Ports</TableHead>
          <TableHead>
            <span className="sr-only">Console</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {data.map((c) => (
          <TableRow key={c.name}>
            <TableCell>{c.service}</TableCell>
            <TableCell>
              <span className="inline-flex items-center gap-2">
                <Junction health={c.state === 'running' ? 'running' : 'stopped'} />
                {c.status}
              </span>
            </TableCell>
            <TableCell>
              <code>{c.image}</code>
            </TableCell>
            <TableCell className="whitespace-normal">
              {c.publishers.map((p) => (
                <code key={`${p.publishedPort}/${p.protocol}`} className="mr-2">
                  {p.publishedPort}→{p.targetPort}/{p.protocol}
                </code>
              ))}
            </TableCell>
            <TableCell className="text-right">
              {c.state === 'running' && (
                <Button
                  size="sm"
                  variant="outline"
                  disabled={props.consoleOpen}
                  title={props.consoleOpen ? 'Close the open console first' : `Open a terminal in ${c.name}`}
                  onClick={() => props.onConsole({ container: c.name, service: c.service })}
                >
                  Console
                </Button>
              )}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </DataTable>
  )
}

function Logs({ name }: { name: string }) {
  const [service, setService] = useState('')
  const { data, error, reload } = usePoll(
    async () => {
      const r = await api.GET('/api/stacks/{name}/logs', {
        params: { path: { name }, query: { tail: 300, ...(service ? { service } : {}) } },
      })
      if (r.error) throw new Error(problem(r.error))
      return r.data.logs
    },
    0,
    [name, service],
  )
  return (
    <div>
      <div className="mb-4 flex flex-wrap items-center gap-2">
        <Label htmlFor="svc">Service</Label>
        <Input
          id="svc"
          className="w-56"
          value={service}
          onChange={(e) => setService(e.target.value)}
          placeholder="All services"
        />
        <Button variant="outline" onClick={reload}>
          Refresh
        </Button>
      </div>
      {error ? <ErrorText>{error}</ErrorText> : <ConsoleOutput>{data || 'No log output yet.'}</ConsoleOutput>}
    </div>
  )
}

function History({ name, onOpen }: { name: string; onOpen: (id: number) => void }) {
  const { data, error } = usePoll(
    async () => {
      const r = await api.GET('/api/stacks/{name}/operations', {
        params: { path: { name }, query: { limit: 50 } },
      })
      if (r.error) throw new Error(problem(r.error))
      return r.data.operations
    },
    5000,
    [name],
  )
  if (error) return <ErrorText>{error}</ErrorText>
  if (!data) return null
  if (data.length === 0) return <Empty>Nothing has run on this stack yet.</Empty>
  return (
    <DataTable>
      <TableHeader>
        <TableRow>
          <TableHead>Action</TableHead>
          <TableHead>Result</TableHead>
          <TableHead>Started</TableHead>
          <TableHead>Took</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {data.map((o) => (
          <TableRow key={o.id}>
            <TableCell>
              <Button variant="link" className="h-auto p-0 font-semibold text-rail underline" onClick={() => onOpen(o.id)}>
                {o.action}
              </Button>
            </TableCell>
            <TableCell className={o.status === 'failed' ? 'text-destructive' : undefined}>{o.status}</TableCell>
            <TableCell>{new Date(o.startedAt).toLocaleString()}</TableCell>
            <TableCell>{duration(o)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </DataTable>
  )
}

function duration(o: Operation) {
  if (!o.finishedAt) return '…'
  const s = (Date.parse(o.finishedAt) - Date.parse(o.startedAt)) / 1000
  return s < 60 ? `${s.toFixed(1)} s` : `${Math.round(s / 60)} min`
}

function OperationPanel(props: { id: number; onClose: () => void; onFinished: () => void }) {
  const [op, setOp] = useState<Operation>()

  useEffect(() => {
    let stopped = false
    let timer: ReturnType<typeof setTimeout>
    async function tick() {
      const { data } = await api.GET('/api/operations/{id}', { params: { path: { id: props.id } } })
      if (stopped || !data) return
      setOp(data)
      if (data.status === 'running') timer = setTimeout(tick, 1000)
      else props.onFinished()
    }
    void tick()
    return () => {
      stopped = true
      clearTimeout(timer)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [props.id])

  const status = op?.status ?? 'running'
  return (
    <section
      aria-live="polite"
      className={cn(
        'mb-4 rounded-md border border-l-4 bg-card px-4 pt-3 pb-4',
        status === 'running' && 'border-l-rail',
        status === 'succeeded' && 'border-l-running',
        status === 'failed' && 'border-l-destructive',
      )}
    >
      <header className="mb-2 flex items-center justify-between">
        <strong className="first-letter:uppercase">{op ? `${op.action}: ${op.status}` : 'Starting…'}</strong>
        <Button variant="ghost" size="sm" className="text-muted-foreground" onClick={props.onClose}>
          Close
        </Button>
      </header>
      {op?.error && <ErrorText className="mb-2">{op.error}</ErrorText>}
      <ConsoleOutput>{op?.output || 'Waiting for output…'}</ConsoleOutput>
    </section>
  )
}
