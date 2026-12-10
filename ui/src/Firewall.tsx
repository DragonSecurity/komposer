import { useEffect, useRef, useState } from 'react'
import {
  api,
  problem,
  type ApplyRecord,
  type FirewallPolicy,
  type FirewallPreview,
  type FirewallRule,
} from './api/client'
import { usePoll } from './hooks'
import { ArrowDown, ArrowUp, ChevronRight, Plus, TriangleAlert, X } from 'lucide-react'
import { Callout, ConsoleOutput, DataTable, ErrorText, Hint, PageHeader } from '@/components/bits'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'
import { cn } from '@/lib/utils'

// Rows need stable keys: the port and source inputs are uncontrolled, and an
// index key would show one rule's text in another after a move or delete.
let nextKey = 1
const newKey = () => nextKey++

const blankRule = (): FirewallRule => ({
  description: '',
  protocol: 'tcp',
  portFrom: 0,
  portTo: 0,
  sources: [],
  action: 'accept',
  enabled: true,
})

const portText = (r: FirewallRule) =>
  r.portFrom === 0 ? '' : r.portTo && r.portTo > r.portFrom ? `${r.portFrom}-${r.portTo}` : `${r.portFrom}`

function parsePorts(text: string): Pick<FirewallRule, 'portFrom' | 'portTo'> {
  const [a, b] = text.split('-').map((s) => Number.parseInt(s.trim(), 10))
  return { portFrom: Number.isFinite(a) ? a : 0, portTo: Number.isFinite(b) ? b : 0 }
}

export function Firewall() {
  const state = usePoll(
    async () => {
      const { data, error } = await api.GET('/api/firewall')
      if (error) throw new Error(problem(error))
      return data
    },
    4000,
    [],
  )
  const [draft, setDraft] = useState<FirewallPolicy>()
  const [keys, setKeys] = useState<number[]>([])
  const [dirty, setDirty] = useState(false)
  const [preview, setPreview] = useState<FirewallPreview>()
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)

  // Take the server's policy unless the operator is mid-edit.
  useEffect(() => {
    if (state.data && !dirty) {
      setDraft(state.data.policy)
      setKeys((k) => (k.length === state.data!.policy.rules.length ? k : state.data!.policy.rules.map(newKey)))
    }
  }, [state.data, dirty])

  if (state.error)
    return (
      <div>
        <PageHeader title="Firewall" />
        <ErrorText>{state.error}</ErrorText>
      </div>
    )
  if (!state.data || !draft) return <div aria-busy="true" />
  const st = state.data

  const edit = (p: Partial<FirewallPolicy>) => {
    setDraft({ ...draft, ...p })
    setDirty(true)
    setPreview(undefined)
  }
  const editRule = (i: number, r: Partial<FirewallRule>) =>
    edit({ rules: draft.rules.map((x, j) => (j === i ? { ...x, ...r } : x)) })
  const moveRule = (i: number, by: -1 | 1) => {
    const rules = [...draft.rules]
    const k = [...keys]
    ;[rules[i], rules[i + by]] = [rules[i + by], rules[i]]
    ;[k[i], k[i + by]] = [k[i + by], k[i]]
    setKeys(k)
    edit({ rules })
  }
  const removeRule = (i: number) => {
    setKeys(keys.filter((_, j) => j !== i))
    edit({ rules: draft.rules.filter((_, j) => j !== i) })
  }
  const addRule = () => {
    setKeys([...keys, newKey()])
    edit({ rules: [...draft.rules, blankRule()] })
  }

  async function save(): Promise<boolean> {
    setBusy(true)
    setError(undefined)
    const { error } = await api.PUT('/api/firewall/policy', { body: draft! })
    setBusy(false)
    if (error) {
      setError(problem(error))
      return false
    }
    setDirty(false)
    await state.reload()
    return true
  }

  async function runPreview() {
    if (dirty && !(await save())) return
    setBusy(true)
    const { data, error } = await api.POST('/api/firewall/preview')
    setBusy(false)
    if (error) return setError(problem(error))
    setPreview(data)
  }

  async function apply(force: boolean) {
    setBusy(true)
    setError(undefined)
    const { error } = await api.POST('/api/firewall/apply', { body: { force } })
    setBusy(false)
    if (error) return setError(problem(error))
    setPreview(undefined)
    await state.reload()
  }

  const blocking = preview?.findings.filter((f) => f.severity === 'block') ?? []

  return (
    <div>
      <PageHeader
        title="Firewall"
        lede="Inbound rules for this host, including the container ports Docker publishes, which normally skip the host firewall. Rules are checked from top to bottom, and the first match wins."
      />

      {!st.available && (
        <Alert className="mb-5 border-partial/40 bg-warn-surface">
          <TriangleAlert />
          <AlertDescription className="text-foreground">
            This host can’t be managed: {st.unavailable}. You can still edit and preview rules.
          </AlertDescription>
        </Alert>
      )}

      {st.pending && <TrialBanner rec={st.pending} onDone={state.reload} />}

      <section className="my-5 flex flex-wrap items-center gap-x-7 gap-y-3" aria-label="Policy">
        <CheckField id="fw-enabled" checked={draft.enabled} onChange={(v) => edit({ enabled: v })}>
          Manage this host’s firewall
        </CheckField>
        <fieldset disabled={!draft.enabled} className="flex items-center gap-3 disabled:opacity-55">
          <legend className="float-left mr-3 text-sm font-semibold">Traffic no rule matches</legend>
          <RadioGroup
            value={draft.defaultPolicy}
            onValueChange={(v) => edit({ defaultPolicy: v as FirewallPolicy['defaultPolicy'] })}
            className="flex gap-4"
            disabled={!draft.enabled}
          >
            {(['drop', 'accept'] as const).map((v) => (
              <div key={v} className="flex items-center gap-2">
                <RadioGroupItem value={v} id={`default-${v}`} />
                <Label htmlFor={`default-${v}`} className="font-normal">
                  {v === 'drop' ? 'Drop' : 'Accept'}
                </Label>
              </div>
            ))}
          </RadioGroup>
        </fieldset>
        <CheckField
          id="fw-published"
          checked={draft.filterPublished}
          disabled={!draft.enabled}
          onChange={(v) => edit({ filterPublished: v })}
        >
          Apply rules to ports published by containers
        </CheckField>
        <CheckField id="fw-ping" checked={draft.allowPing} disabled={!draft.enabled} onChange={(v) => edit({ allowPing: v })}>
          Answer ping
        </CheckField>
      </section>

      <section className="mb-5 flex flex-wrap items-end gap-x-7 gap-y-3" aria-label="Safety">
        <div className="grid gap-1.5">
          <Label htmlFor="ssh">SSH port</Label>
          <Input id="ssh" type="number" min={1} max={65535} value={draft.sshPort} className="w-36"
            onChange={(e) => edit({ sshPort: Number(e.target.value) })} />
        </div>
        <div className="grid gap-1.5">
          <Label htmlFor="window">Seconds to confirm an apply</Label>
          <Input id="window" type="number" min={15} max={600} value={draft.confirmSeconds} className="w-36"
            onChange={(e) => edit({ confirmSeconds: Number(e.target.value) })} />
        </div>
      </section>

      <DataTable>
        <TableHeader>
          <TableRow>
            <TableHead className="w-10"><span className="sr-only">On</span></TableHead>
            <TableHead>Description</TableHead>
            <TableHead>Protocol</TableHead>
            <TableHead>Port</TableHead>
            <TableHead>From</TableHead>
            <TableHead>Action</TableHead>
            <TableHead><span className="sr-only">Order</span></TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {draft.rules.map((r, i) => (
            <TableRow key={keys[i] ?? `i${i}`} className={cn(!r.enabled && '[&>td:not(:first-child)]:opacity-45')}>
              <TableCell>
                <Checkbox aria-label="Rule enabled" checked={r.enabled}
                  onCheckedChange={(v) => editRule(i, { enabled: v === true })} />
              </TableCell>
              <TableCell className="min-w-40">
                <Input aria-label="Description" value={r.description} maxLength={64} className="h-8"
                  onChange={(e) => editRule(i, { description: e.target.value })} />
              </TableCell>
              <TableCell>
                <Select value={r.protocol} onValueChange={(v) => editRule(i, { protocol: v as FirewallRule['protocol'] })}>
                  <SelectTrigger size="sm" aria-label="Protocol" className="w-24">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="tcp">TCP</SelectItem>
                    <SelectItem value="udp">UDP</SelectItem>
                    <SelectItem value="both">Both</SelectItem>
                  </SelectContent>
                </Select>
              </TableCell>
              <TableCell>
                <Input aria-label="Port or range" className="h-8 w-28 font-mono" defaultValue={portText(r)} placeholder="443"
                  onBlur={(e) => editRule(i, parsePorts(e.target.value))} />
              </TableCell>
              <TableCell className="min-w-44">
                <Input aria-label="Sources" className="h-8 font-mono" defaultValue={r.sources.join(', ')} placeholder="Anywhere"
                  onBlur={(e) => editRule(i, { sources: e.target.value.split(/[\s,]+/).filter(Boolean) })} />
              </TableCell>
              <TableCell>
                <Select value={r.action} onValueChange={(v) => editRule(i, { action: v as FirewallRule['action'] })}>
                  <SelectTrigger size="sm" aria-label="Action"
                    className={cn('w-24', r.action === 'drop' && 'font-semibold text-destructive')}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="accept">Allow</SelectItem>
                    <SelectItem value="drop">Drop</SelectItem>
                  </SelectContent>
                </Select>
              </TableCell>
              <TableCell className="whitespace-nowrap">
                <Button variant="ghost" size="icon-sm" aria-label="Move up" disabled={i === 0} onClick={() => moveRule(i, -1)}>
                  <ArrowUp />
                </Button>
                <Button variant="ghost" size="icon-sm" aria-label="Move down" disabled={i === draft.rules.length - 1}
                  onClick={() => moveRule(i, 1)}>
                  <ArrowDown />
                </Button>
                <Button variant="ghost" size="icon-sm" aria-label="Remove rule" onClick={() => removeRule(i)}>
                  <X />
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </DataTable>
      <Button variant="outline" className="mt-2.5 mb-2 border-dashed text-muted-foreground hover:border-rail hover:text-rail"
        onClick={addRule}>
        <Plus />
        Add rule
      </Button>

      {error && <ErrorText>{error}</ErrorText>}
      <div className="my-4 flex flex-wrap items-center gap-2">
        <Button variant="outline" disabled={!dirty || busy} onClick={save}>Save draft</Button>
        <Button disabled={busy || !!st.pending} onClick={runPreview}>Review changes</Button>
        {dirty && <span className="text-partial">Unsaved</span>}
      </div>

      {preview && (
        <section className="mt-4 mb-8 grid gap-3" aria-label="Review">
          {preview.findings.length > 0 && (
            <ul className="grid list-none gap-1.5 p-0">
              {preview.findings.map((f) => (
                <li key={f.message}>
                  <Callout tone={f.severity === 'block' ? 'danger' : 'warn'}>{f.message}</Callout>
                </li>
              ))}
            </ul>
          )}
          {preview.checkError && <Callout tone="warn">nft could not check this ruleset: {preview.checkError}</Callout>}
          {!preview.changed && <Hint className="mt-0">This matches what is already applied.</Hint>}
          <ConsoleOutput>{preview.ruleset}</ConsoleOutput>
          <ApplyControls
            blocking={blocking.length > 0}
            disabled={busy || !st.available || !!preview.checkError}
            seconds={draft.confirmSeconds}
            onApply={apply}
          />
        </section>
      )}

      {st.otherTables.length > 0 && (
        <Hint className="max-w-[70ch]">
          Other firewall tables on this host: {st.otherTables.join(', ')}. Komposer leaves them alone,
          and any traffic they drop stays dropped.
        </Hint>
      )}

      <History />
    </div>
  )
}

function CheckField(props: {
  id: string
  checked: boolean
  disabled?: boolean
  onChange: (v: boolean) => void
  children: React.ReactNode
}) {
  return (
    <div className={cn('flex items-center gap-2', props.disabled && 'opacity-55')}>
      <Checkbox id={props.id} checked={props.checked} disabled={props.disabled}
        onCheckedChange={(v) => props.onChange(v === true)} />
      <Label htmlFor={props.id} className="font-normal">{props.children}</Label>
    </div>
  )
}

function ApplyControls(props: {
  blocking: boolean
  disabled: boolean
  seconds: number
  onApply: (force: boolean) => void
}) {
  const [understood, setUnderstood] = useState(false)
  if (!props.blocking) {
    return (
      <div className="flex flex-wrap items-center gap-3">
        <Button disabled={props.disabled} onClick={() => props.onApply(false)}>
          Apply for {props.seconds} seconds
        </Button>
        <Hint className="mt-0">You’ll then choose to keep the rules or let them roll back.</Hint>
      </div>
    )
  }
  return (
    <div className="flex flex-wrap items-center gap-3">
      <div className="flex items-center gap-2">
        <Checkbox id="understood" checked={understood} onCheckedChange={(v) => setUnderstood(v === true)} />
        <Label htmlFor="understood" className="font-normal">I understand I may lose access to this host</Label>
      </div>
      <Button variant="destructive" disabled={props.disabled || !understood} onClick={() => props.onApply(true)}>
        Apply anyway
      </Button>
    </div>
  )
}

/** The trial window: rules are live, and roll back unless kept. */
function TrialBanner({ rec, onDone }: { rec: ApplyRecord; onDone: () => void }) {
  const total = Date.parse(rec.deadline) - Date.parse(rec.createdAt)
  const [left, setLeft] = useState(() => Date.parse(rec.deadline) - Date.now())
  const [error, setError] = useState<string>()
  const refreshed = useRef(false)
  useEffect(() => {
    const id = setInterval(() => {
      const ms = Date.parse(rec.deadline) - Date.now()
      setLeft(ms)
      // Give the server's rollback a moment to land, then refresh once.
      if (ms <= -1500 && !refreshed.current) {
        refreshed.current = true
        onDone()
      }
    }, 250)
    return () => clearInterval(id)
  }, [rec.deadline, onDone])

  async function act(path: '/api/firewall/confirm' | '/api/firewall/rollback') {
    const { error } = await api.POST(path)
    if (error) setError(problem(error))
    onDone()
  }

  const secs = Math.max(0, Math.ceil(left / 1000))
  // The one loud element on the page: inverted, whatever the theme.
  return (
    <section role="alert" className="relative mb-6 overflow-hidden rounded-md bg-primary text-primary-foreground">
      <div
        aria-hidden
        className="absolute inset-x-0 top-0 h-[5px] origin-left bg-partial transition-transform duration-250 ease-linear"
        style={{ transform: `scaleX(${Math.max(0, left / total)})` }}
      />
      <div className="px-6 pt-5 pb-2">
        <p className="mb-1.5 text-[1.465rem] font-extrabold tracking-tight">The new rules are live on trial</p>
        <p className="mb-2 max-w-[62ch]">
          If you can see this, you can still reach komposer. Keep the rules within{' '}
          <strong>{secs} s</strong> or they roll back automatically.
        </p>
        {error && <p className="mb-2 font-semibold">{error}</p>}
        <div className="my-4 flex flex-wrap gap-2">
          <Button className="bg-primary-foreground text-primary hover:bg-primary-foreground/90"
            onClick={() => act('/api/firewall/confirm')}>
            Keep these rules
          </Button>
          <Button variant="outline"
            className="border-primary-foreground/40 bg-transparent text-primary-foreground hover:bg-primary-foreground/10 hover:text-primary-foreground dark:bg-transparent"
            onClick={() => act('/api/firewall/rollback')}>
            Roll back now
          </Button>
        </div>
      </div>
    </section>
  )
}

const statusLabel: Record<ApplyRecord['status'], string> = {
  pending: 'Waiting for confirmation',
  confirmed: 'Kept',
  rolled_back: 'Rolled back',
  failed: 'Failed',
}

function History() {
  const { data } = usePoll(
    async () => {
      const r = await api.GET('/api/firewall/history')
      if (r.error) throw new Error(problem(r.error))
      return r.data.applies
    },
    5000,
    [],
  )
  if (!data || data.length === 0) return null
  return (
    <Collapsible className="mt-8">
      <CollapsibleTrigger className="group mb-3 flex items-center gap-1.5 rounded-sm font-semibold outline-none focus-visible:ring-[3px] focus-visible:ring-ring/50">
        <ChevronRight className="size-4 transition-transform group-data-[state=open]:rotate-90" aria-hidden />
        Apply history
      </CollapsibleTrigger>
      <CollapsibleContent>
        <DataTable>
          <TableHeader>
            <TableRow>
              <TableHead>When</TableHead>
              <TableHead>Result</TableHead>
              <TableHead>From</TableHead>
              <TableHead>Note</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {data.map((a) => (
              <TableRow key={a.id}>
                <TableCell>{new Date(a.createdAt).toLocaleString()}</TableCell>
                <TableCell className={a.status === 'failed' ? 'text-destructive' : undefined}>
                  {statusLabel[a.status]}
                  {a.forced && ' (forced)'}
                </TableCell>
                <TableCell><code>{a.client}</code></TableCell>
                <TableCell className="whitespace-normal">{a.note}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </DataTable>
      </CollapsibleContent>
    </Collapsible>
  )
}
