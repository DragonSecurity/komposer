import { useState } from 'react'
import { Check, ChevronRight, CircleX, LoaderCircle } from 'lucide-react'
import { api, problem, type BackupCoverage, type BackupRun, type BackupState } from './api/client'
import { usePoll } from './hooks'
import { Callout, DataTable, Empty, ErrorText, Hint, PageHeader } from '@/components/bits'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from '@/components/ui/collapsible'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table'

const when = (t: string) => new Date(t).toLocaleString(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function size(n: number) {
  for (const unit of ['B', 'KB', 'MB', 'GB']) {
    if (n < 1024) return `${n < 10 && unit !== 'B' ? n.toFixed(1) : Math.round(n)} ${unit}`
    n /= 1024
  }
  return `${n.toFixed(1)} TB`
}

export function Backups() {
  const [error, setError] = useState<string>()
  const state = usePoll(
    async () => {
      const [a, b] = await Promise.all([api.GET('/api/backups'), api.GET('/api/backups/runs')])
      if (a.error) throw new Error(problem(a.error))
      if (b.error) throw new Error(problem(b.error))
      return { ...a.data, runs: b.data.runs }
    },
    // Constant: usePoll starts over when it changes, which would reset the form.
    3000,
    [],
  )
  const coverage = usePoll(
    async () => {
      const { data, error } = await api.GET('/api/backups/coverage')
      if (error) throw new Error(problem(error))
      return data.stacks
    },
    0,
    [],
  )

  if (!state.data)
    return (
      <div aria-busy={!state.error}>
        <PageHeader title="Backups" />
        {state.error && <ErrorText>{state.error}</ErrorText>}
      </div>
    )
  const st = state.data
  const ready = !!st.settings.repository && st.hasSecretKey && st.hasPassword

  async function start() {
    setError(undefined)
    const { error } = await api.POST('/api/backups/runs')
    if (error) setError(problem(error))
    await state.reload()
  }

  return (
    <div className="grid gap-10">
      <div>
        <PageHeader
          title="Backups"
          lede="Every night, komposer exports each stack’s data on this host, then uploads an encrypted copy."
        />
        {st.overdue && (
          <Callout tone="danger" className="mb-4">
            No backup has fully worked since {st.lastSuccess ? when(st.lastSuccess) : 'nightly backups were turned on'}.
          </Callout>
        )}
        <dl className="mb-4 flex flex-wrap gap-x-10 gap-y-3">
          <Fact label="Last complete backup">{st.lastSuccess ? when(st.lastSuccess) : 'None yet'}</Fact>
          <Fact label="Next">{st.next ? when(st.next) : 'Nightly backups are off'}</Fact>
          <Fact label="On this host">
            <code>{st.folder}</code>
          </Fact>
        </dl>
        <Button onClick={start} disabled={!ready || st.running}>
          {st.running ? 'Backing up…' : 'Back up now'}
        </Button>
        {!ready && <Hint>Fill in the storage settings below first.</Hint>}
        {(error ?? state.error) && <ErrorText className="mt-2">{error ?? state.error}</ErrorText>}
      </div>

      <section aria-labelledby="covered">
        <Heading id="covered">What’s backed up</Heading>
        {coverage.error && <ErrorText>{coverage.error}</ErrorText>}
        {coverage.data && <CoverageTable stacks={coverage.data} />}
        {!coverage.data && !coverage.error && <Hint>Checking each stack…</Hint>}
      </section>

      <section aria-labelledby="history">
        <Heading id="history">History</Heading>
        {st.runs.length === 0 ? (
          <Empty>No backups yet.</Empty>
        ) : (
          <ul className="divide-y overflow-hidden rounded-md border bg-card">
            {st.runs.map((r) => (
              <Run key={r.id} run={r} />
            ))}
          </ul>
        )}
      </section>

      <section aria-labelledby="storage">
        <Heading id="storage">Storage and schedule</Heading>
        <SettingsForm state={st} onSaved={state.reload} />
      </section>
    </div>
  )
}

const Heading = ({ id, children }: { id: string; children: React.ReactNode }) => (
  <h2 id={id} className="mb-3 text-[1.172rem] font-bold">
    {children}
  </h2>
)

const Fact = ({ label, children }: { label: string; children: React.ReactNode }) => (
  <div>
    <dt className="text-[0.8rem] text-muted-foreground">{label}</dt>
    <dd className="font-medium">{children}</dd>
  </div>
)

function CoverageTable({ stacks }: { stacks: BackupCoverage[] }) {
  return (
    <>
      <DataTable>
        <TableHeader>
          <TableRow>
            <TableHead>Stack</TableHead>
            <TableHead>Backed up</TableHead>
            <TableHead>Not backed up</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {stacks.map((s) => (
            <TableRow key={s.stack} className="align-top">
              <TableCell className="font-medium">
                <a href={`#/stacks/${s.stack}`} className="hover:underline">
                  {s.stack}
                </a>
              </TableCell>
              <TableCell className="whitespace-normal">
                {s.error ? (
                  <ErrorText>The compose file has a problem: {s.error}</ErrorText>
                ) : (
                  <>
                    Compose file, <code>.env</code> and files
                    {s.exports?.map((e) => (
                      <div key={e.name}>
                        <code>{e.name}</code> <span className="text-muted-foreground">from {e.service}</span>
                      </div>
                    ))}
                  </>
                )}
              </TableCell>
              <TableCell className="whitespace-normal">
                {s.uncovered?.map((u) => (
                  <div key={u.service + u.target} className="text-partial">
                    {u.service}: <code>{u.source || u.target}</code>
                  </div>
                ))}
                {/* A folder already listed as a service's data needs no second line. */}
                {s.skipped
                  ?.filter((p) => !s.uncovered?.some((u) => p !== '.' && u.source.endsWith('/' + p)))
                  .map((p) => (
                    <div key={p} className="text-muted-foreground">
                      Folder <code>{p === '.' ? './' : `./${p}`}</code>
                    </div>
                  ))}
                {s.hostFiles?.map((h) => (
                  <div key={h.service + h.target} className="text-partial">
                    From the host: <code>{h.source}</code>
                  </div>
                ))}
                {!s.uncovered?.length && !s.skipped?.length && !s.hostFiles?.length && !s.error && (
                  <span className="text-muted-foreground">Nothing</span>
                )}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </DataTable>
      <Hint>
        Live data can’t be copied safely while it’s in use. Add an export under <code>x-komposer.backup</code> in the
        stack’s compose file. If a folder only holds configuration, mount it <code>:ro</code> and it will be copied.
      </Hint>
      <Hint>
        Files from the host, such as an unseal key, are never backed up. Keep your own copy of any you made somewhere
        other than this host: without them, <code>komposer restore -check</code> reports that a restore cannot finish.
      </Hint>
    </>
  )
}

const marks = {
  running: <LoaderCircle className="size-4 shrink-0 animate-spin text-rail" aria-hidden />,
  succeeded: <Check className="size-4 shrink-0 text-running" aria-hidden />,
  failed: <CircleX className="size-4 shrink-0 text-destructive" aria-hidden />,
}

function outcome(r: BackupRun) {
  if (r.status === 'running') return 'Running'
  if (r.status === 'succeeded') return 'Complete'
  const steps = r.steps ?? []
  const bad = steps.filter((s) => s.status === 'failed').map((s) => s.name)
  const what = bad.length ? `failed: ${bad.join(', ')}` : 'komposer was stopped'
  return r.uploaded ? `Uploaded, but ${what}` : `Not uploaded, ${what}`
}

function Run({ run }: { run: BackupRun }) {
  return (
    <li>
      <Collapsible>
        <CollapsibleTrigger className="group flex w-full items-center gap-3 px-4 py-2.5 text-left text-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset">
          {marks[run.status]}
          <span className="w-44 shrink-0">{when(run.startedAt)}</span>
          <span className="min-w-0 flex-1">{outcome(run)}</span>
          <ChevronRight className="size-4 text-muted-foreground transition-transform group-data-[state=open]:rotate-90" aria-hidden />
        </CollapsibleTrigger>
        <CollapsibleContent>
          <ul className="grid gap-1.5 border-t px-4 py-3 text-sm">
            {run.steps?.map((s) => {
              // Cut off by a restart: the run is over, so the step is too.
              const status = s.status === 'running' && run.status !== 'running' ? 'failed' : s.status
              return (
                <li key={s.name} className="flex items-start gap-3">
                  <span className="mt-0.5">{marks[status]}</span>
                  <div className="min-w-0 flex-1">
                    {s.name}
                    <span className="sr-only">, {status}</span>
                    {s.detail && (
                      <pre className={`mt-0.5 font-mono text-xs break-words whitespace-pre-wrap ${status === 'failed' ? 'text-destructive' : 'text-muted-foreground'}`}>
                        {s.detail}
                      </pre>
                    )}
                  </div>
                  <span className="shrink-0 text-muted-foreground">
                    {s.bytes ? size(s.bytes) : ''} {s.seconds > 0 && `${s.seconds}s`}
                  </span>
                </li>
              )
            })}
          </ul>
        </CollapsibleContent>
      </Collapsible>
    </li>
  )
}

function randomPassword() {
  const b = crypto.getRandomValues(new Uint8Array(30))
  return btoa(String.fromCharCode(...b)).replaceAll('+', '-').replaceAll('/', '_')
}

function SettingsForm({ state, onSaved }: { state: BackupState; onSaved: () => Promise<void> }) {
  const [draft, setDraft] = useState(state.settings)
  const [secret, setSecret] = useState('')
  const [password, setPassword] = useState('')
  const [generated, setGenerated] = useState(false)
  const [busy, setBusy] = useState<string>()
  const [msg, setMsg] = useState<{ ok: boolean; text: string }>()
  const [missing, setMissing] = useState(false)

  const set = (p: Partial<typeof draft>) => {
    setDraft({ ...draft, ...p })
    setMsg(undefined)
    setMissing(false)
  }
  const text = (key: 'repository' | 'region' | 'accessKeyId' | 'time') => ({
    id: `bk-${key}`,
    value: draft[key],
    onChange: (e: React.ChangeEvent<HTMLInputElement>) => set({ [key]: e.target.value }),
  })
  const count = (key: 'keepDaily' | 'keepWeekly' | 'keepMonthly') => ({
    id: `bk-${key}`,
    type: 'number',
    min: key === 'keepDaily' ? 1 : 0,
    className: 'w-20',
    value: draft[key],
    onChange: (e: React.ChangeEvent<HTMLInputElement>) => set({ [key]: Number(e.target.value) }),
  })

  async function save(): Promise<boolean> {
    const { data, error } = await api.PUT('/api/backups/settings', {
      body: { ...draft, secretAccessKey: secret || undefined, password: password || undefined },
    })
    if (error) {
      setMsg({ ok: false, text: problem(error) })
      return false
    }
    setDraft(data.settings)
    setSecret('')
    // A generated password stays on screen: it is the only chance to copy it.
    if (!generated) setPassword('')
    await onSaved()
    return true
  }

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setBusy('save')
    setMsg(undefined)
    if (await save()) setMsg({ ok: true, text: 'Saved.' })
    setBusy(undefined)
  }

  async function connect(create: boolean) {
    setBusy('connect')
    setMsg(undefined)
    setMissing(false)
    if (await save()) {
      const { data, error } = await api.POST('/api/backups/connect', { body: { create } })
      if (error) setMsg({ ok: false, text: problem(error) })
      else if (data.status === 'missing') setMissing(true)
      else setMsg({ ok: true, text: create ? 'Saved. The repository is ready.' : 'Saved. The connection works.' })
    }
    setBusy(undefined)
  }

  return (
    <form onSubmit={submit} className="grid max-w-2xl gap-5">
      <Field id="bk-repository" label="Repository" hint="Use your region’s endpoint, then the bucket, then a folder in it. Any S3-compatible storage works.">
        <Input {...text('repository')} placeholder="s3:https://s3.us-east-1.amazonaws.com/my-bucket/komposer" spellCheck={false} />
      </Field>
      <div className="grid gap-5 sm:grid-cols-[10rem_1fr]">
        <Field id="bk-region" label="Region">
          <Input {...text('region')} placeholder="us-east-1" spellCheck={false} />
        </Field>
        <Field id="bk-accessKeyId" label="Access key ID">
          <Input {...text('accessKeyId')} autoComplete="off" spellCheck={false} />
        </Field>
      </div>
      <Field id="bk-secret" label="Secret access key">
        <Input id="bk-secret" type="password" autoComplete="new-password" value={secret} placeholder={state.hasSecretKey ? 'Saved. Leave empty to keep it.' : ''}
          onChange={(e) => { setSecret(e.target.value); setMsg(undefined) }} />
      </Field>
      <Field id="bk-password" label="Encryption password">
        <div className="flex gap-2">
          <Input id="bk-password" type={generated ? 'text' : 'password'} autoComplete="new-password" value={password} spellCheck={false}
            className={generated ? 'font-mono' : undefined} readOnly={generated}
            placeholder={state.hasPassword ? 'Saved. Leave empty to keep it.' : ''}
            onChange={(e) => { setPassword(e.target.value); setMsg(undefined) }} />
          {!state.hasPassword && !generated && (
            <Button type="button" variant="outline" onClick={() => { setPassword(randomPassword()); setGenerated(true) }}>
              Generate
            </Button>
          )}
        </div>
        {(generated || !state.hasPassword) && (
          <Callout tone="warn" className="mt-2 text-sm">
            Save this in your password manager, outside OpenBao. Without it, the backups can’t be opened, even by you.
          </Callout>
        )}
      </Field>
      <div className="flex flex-wrap gap-x-6 gap-y-5">
        <Field id="bk-keepDaily" label="Daily copies"><Input {...count('keepDaily')} /></Field>
        <Field id="bk-keepWeekly" label="Weekly"><Input {...count('keepWeekly')} /></Field>
        <Field id="bk-keepMonthly" label="Monthly"><Input {...count('keepMonthly')} /></Field>
        <Field id="bk-time" label={`Time (${state.timeZone})`}><Input {...text('time')} type="time" className="w-32" /></Field>
      </div>
      <div className="flex items-center gap-2">
        <Checkbox id="bk-enabled" checked={draft.enabled} onCheckedChange={(c) => set({ enabled: c === true })} />
        <Label htmlFor="bk-enabled">Back up every night</Label>
      </div>
      {missing && (
        <Callout tone="warn">
          <p>The bucket answers, but there’s no repository at this path yet. If you’ve backed up here before, check the path.</p>
          <Button type="button" size="sm" className="mt-2" disabled={!!busy} onClick={() => connect(true)}>
            Create repository
          </Button>
        </Callout>
      )}
      <div className="flex flex-wrap items-center gap-3">
        <Button type="submit" disabled={!!busy}>{busy === 'save' ? 'Saving…' : 'Save'}</Button>
        <Button type="button" variant="outline" disabled={!!busy} onClick={() => connect(false)}>
          {busy === 'connect' ? 'Connecting…' : 'Save and test connection'}
        </Button>
        <span role="status" className={msg?.ok ? 'text-sm text-running' : 'text-sm whitespace-pre-wrap text-destructive'}>{msg?.text}</span>
      </div>
    </form>
  )
}

function Field(props: { id: string; label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <Label htmlFor={props.id} className="mb-1.5">{props.label}</Label>
      {props.children}
      {props.hint && <Hint>{props.hint}</Hint>}
    </div>
  )
}
