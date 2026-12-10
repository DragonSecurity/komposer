import { useState } from 'react'
import { File, FilePlus, Folder, FolderPlus, Link2, Trash2 } from 'lucide-react'
import { api, problem, type FileEntry } from './api/client'
import { usePoll } from './hooks'
import { editorClass, Empty, ErrorText, Hint } from '@/components/bits'
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from '@/components/ui/alert-dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Textarea } from '@/components/ui/textarea'
import { cn } from '@/lib/utils'

type Mode = '0644' | '0600' | '0755'
type Creating = 'file' | 'folder'
type Open = { entry: FileEntry; content?: string; error?: string }

const icons = { file: File, folder: Folder, link: Link2, other: File }

/** Files a stack's compose file can mount, such as ./config/app.json. */
export function StackFiles({ name }: { name: string }) {
  const [open, setOpen] = useState<Open>()
  const [text, setText] = useState('')
  const [creating, setCreating] = useState<Creating>()
  const [deleting, setDeleting] = useState<FileEntry>()
  const [msg, setMsg] = useState<{ ok: boolean; text: string }>()
  const [busy, setBusy] = useState(false)
  // What to do once unsaved changes are discarded.
  const [leaving, setLeaving] = useState<() => void>()

  const files = usePoll(
    async () => {
      const r = await api.GET('/api/stacks/{name}/files', { params: { path: { name } } })
      if (r.error) throw new Error(problem(r.error))
      return r.data
    },
    0,
    [name],
  )

  const dirty = open?.content !== undefined && text !== open.content
  const guard = (then: () => void) => (dirty ? setLeaving(() => then) : then())

  async function load(entry: FileEntry) {
    setCreating(undefined)
    setMsg(undefined)
    if (entry.kind !== 'file') return setOpen({ entry })
    setBusy(true)
    const { data, error } = await api.GET('/api/stacks/{name}/files/content', {
      params: { path: { name }, query: { path: entry.path } },
    })
    setBusy(false)
    if (error) return setOpen({ entry, error: problem(error) })
    setOpen({ entry: data.file, content: data.content })
    setText(data.content)
  }

  async function save() {
    if (!open) return
    setBusy(true)
    const saved = text
    const { error } = await api.PUT('/api/stacks/{name}/files/content', {
      params: { path: { name } },
      body: { path: open.entry.path, content: saved },
    })
    setBusy(false)
    if (error) return setMsg({ ok: false, text: problem(error) })
    setOpen({ ...open, content: saved })
    setMsg({ ok: true, text: 'Saved. Restart the stack to load it.' })
    void files.reload()
  }

  async function remove(entry: FileEntry) {
    const { error } = await api.DELETE('/api/stacks/{name}/files', {
      params: { path: { name }, query: { path: entry.path } },
    })
    if (error) return setMsg({ ok: false, text: problem(error) })
    setOpen(undefined)
    setMsg(undefined)
    void files.reload()
  }

  async function created(path: string, kind: Creating) {
    setCreating(undefined)
    await files.reload()
    if (kind === 'file') await load({ path, kind: 'file' } as FileEntry)
  }

  if (files.error) return <ErrorText>{files.error}</ErrorText>
  if (!files.data) return null
  const list = files.data.files
  const folder = open && (open.entry.kind === 'folder' ? open.entry.path : open.entry.path.replace(/\/?[^/]*$/, ''))

  return (
    <div className="grid gap-6 md:grid-cols-[17rem_1fr]">
      <div className="min-w-0">
        <div className="mb-3 flex gap-2">
          <Button variant="outline" size="sm" onClick={() => guard(() => { setMsg(undefined); setCreating('file') })}>
            <FilePlus /> New file
          </Button>
          <Button variant="outline" size="sm" onClick={() => guard(() => { setMsg(undefined); setCreating('folder') })}>
            <FolderPlus /> New folder
          </Button>
        </div>
        {list.length === 0 ? (
          <Hint>No files yet.</Hint>
        ) : (
          <ul aria-label="Files" className="max-h-[32rem] overflow-y-auto rounded-md border bg-card p-1">
            {list.map((e) => {
              const Icon = icons[e.kind]
              const current = !creating && open?.entry.path === e.path
              return (
                <li key={e.path}>
                  <button
                    onClick={() => !current && guard(() => void load(e))}
                    aria-current={current || undefined}
                    title={e.path}
                    style={{ paddingLeft: `${0.5 + (e.path.split('/').length - 1) * 1}rem` }}
                    className={cn(
                      'flex w-full items-center gap-2 rounded-sm py-1 pr-2 text-left text-sm outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring',
                      current && 'bg-primary text-primary-foreground hover:bg-primary',
                    )}
                  >
                    <Icon className="size-4 shrink-0 opacity-70" aria-hidden />
                    <span className="truncate">{e.path.split('/').pop()}</span>
                    <span className="sr-only">, {e.kind} {e.path}</span>
                  </button>
                </li>
              )
            })}
          </ul>
        )}
        {files.data.truncated && <Hint>There are more files than komposer lists.</Hint>}
      </div>

      <div className="min-w-0">
        {creating ? (
          <CreateForm
            key={creating}
            stack={name}
            kind={creating}
            folder={folder}
            onCancel={() => setCreating(undefined)}
            onCreated={(p) => void created(p, creating)}
          />
        ) : !open ? (
          <Empty>
            Create files here and mount them in compose.yaml by relative path, such as{' '}
            <code>./config:/app/config:ro</code>. Up restarts a service when a file it mounts with{' '}
            <code>:ro</code> changes.
          </Empty>
        ) : (
          <div>
            <div className="mb-1.5 flex flex-wrap items-baseline gap-x-3">
              <Label htmlFor="file-content" className="font-mono break-all">{open.entry.path}</Label>
              {dirty && <span className="text-sm text-partial">Unsaved</span>}
              {open.entry.mode && (
                <span className="text-[0.8rem] text-muted-foreground">
                  Mode {open.entry.mode}, owner {open.entry.owner}
                </span>
              )}
            </div>
            {open.error && <ErrorText>{open.error}</ErrorText>}
            {open.entry.kind === 'folder' && <Hint>Only empty folders can be deleted.</Hint>}
            {open.entry.kind === 'link' && <Hint>A symbolic link. Komposer doesn’t follow these.</Hint>}
            {open.content !== undefined && (
              <Textarea
                id="file-content"
                className={editorClass}
                spellCheck={false}
                value={text}
                onChange={(e) => { setText(e.target.value); setMsg(undefined) }}
                rows={20}
              />
            )}
            <div className="my-4 flex flex-wrap items-center gap-2">
              {open.content !== undefined && (
                <Button disabled={!dirty || busy} onClick={save}>Save</Button>
              )}
              {dirty && (
                <Button variant="ghost" className="text-muted-foreground" onClick={() => setText(open.content ?? '')}>
                  Discard changes
                </Button>
              )}
              {msg && <span className={msg.ok ? 'text-running' : 'text-destructive'}>{msg.text}</span>}
              <Button
                variant="outline"
                className="ml-auto text-destructive hover:text-destructive"
                disabled={busy}
                onClick={() => setDeleting(open.entry)}
              >
                <Trash2 /> Delete
              </Button>
            </div>
          </div>
        )}
      </div>

      <Confirm
        open={!!deleting}
        title={`Delete ${deleting?.path}?`}
        body="This can’t be undone. A container that mounts it may stop working."
        cancel="Keep it"
        action="Delete"
        onClose={() => setDeleting(undefined)}
        onConfirm={() => deleting && void remove(deleting)}
      />
      <Confirm
        open={!!leaving}
        title="Discard unsaved changes?"
        body={`Your edits to ${open?.entry.path} haven’t been saved.`}
        cancel="Keep editing"
        action="Discard"
        onClose={() => setLeaving(undefined)}
        onConfirm={() => { setText(open?.content ?? ''); leaving?.() }}
      />
    </div>
  )
}

function CreateForm(props: {
  stack: string
  kind: Creating
  folder?: string
  onCancel: () => void
  onCreated: (path: string) => void
}) {
  const [path, setPath] = useState(props.folder ? `${props.folder}/` : '')
  const [content, setContent] = useState('')
  const [mode, setMode] = useState<Mode>('0644')
  const [owner, setOwner] = useState('')
  const [error, setError] = useState<string>()
  const [busy, setBusy] = useState(false)
  const isFile = props.kind === 'file'
  const clean = path.trim().replace(/^\.\//, '').replace(/\/+$/, '')

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError(undefined)
    const params = { path: { name: props.stack } }
    const own = owner.trim() ? { owner: owner.trim() } : {}
    const { error } = isFile
      ? await api.PUT('/api/stacks/{name}/files/content', {
          params, body: { path: clean, content, mode, create: true, ...own },
        })
      : await api.POST('/api/stacks/{name}/files/folders', { params, body: { path: clean, ...own } })
    setBusy(false)
    if (error) return setError(problem(error))
    props.onCreated(clean)
  }

  return (
    <form onSubmit={submit} className="grid gap-4">
      <div className="grid gap-1.5">
        <Label htmlFor="new-path">{isFile ? 'File path' : 'Folder path'}</Label>
        <Input
          id="new-path"
          className="bg-card font-mono"
          value={path}
          onChange={(e) => setPath(e.target.value)}
          placeholder={isFile ? 'openbao/config/config.json' : 'openbao/data'}
          autoFocus
        />
        <Hint className="mt-0">Relative to the stack’s folder. Missing folders are created.</Hint>
      </div>
      <div className="flex flex-wrap gap-x-6 gap-y-4">
        {isFile && (
          <div className="grid content-start gap-1.5">
            <Label htmlFor="new-mode">Who can read it</Label>
            <Select value={mode} onValueChange={(v) => setMode(v as Mode)}>
              <SelectTrigger id="new-mode" className="w-56 bg-card"><SelectValue /></SelectTrigger>
              <SelectContent>
                <SelectItem value="0644">Everyone (0644)</SelectItem>
                <SelectItem value="0600">Owner only (0600)</SelectItem>
                <SelectItem value="0755">Executable script (0755)</SelectItem>
              </SelectContent>
            </Select>
          </div>
        )}
        <div className="grid content-start gap-1.5">
          <Label htmlFor="new-owner">Owner (optional)</Label>
          <Input id="new-owner" className="w-40 bg-card font-mono" value={owner} onChange={(e) => setOwner(e.target.value)}
            placeholder="uid:gid" />
          <Hint className="mt-0 max-w-[40ch]">
            Set this when the container doesn’t run as root and must write here. OpenBao is 100:1000.
          </Hint>
        </div>
      </div>
      {isFile && (
        <div className="grid gap-1.5">
          <Label htmlFor="new-content">Content</Label>
          <Textarea id="new-content" className={editorClass} spellCheck={false} value={content}
            onChange={(e) => setContent(e.target.value)} rows={16} />
        </div>
      )}
      {error && <ErrorText>{error}</ErrorText>}
      <div className="flex gap-2">
        <Button type="submit" disabled={!clean || busy}>{isFile ? 'Create file' : 'Create folder'}</Button>
        <Button type="button" variant="ghost" onClick={props.onCancel}>Cancel</Button>
      </div>
    </form>
  )
}

function Confirm(props: {
  open: boolean
  title: string
  body: string
  cancel: string
  action: string
  onClose: () => void
  onConfirm: () => void
}) {
  return (
    <AlertDialog open={props.open} onOpenChange={(o) => !o && props.onClose()}>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{props.title}</AlertDialogTitle>
          <AlertDialogDescription>{props.body}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{props.cancel}</AlertDialogCancel>
          <AlertDialogAction variant="destructive" onClick={props.onConfirm}>{props.action}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
