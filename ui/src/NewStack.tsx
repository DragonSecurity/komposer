import { useState } from 'react'
import { api, problem } from './api/client'
import { go } from './hooks'
import { editorClass, ErrorText, Hint, PageHeader } from '@/components/bits'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { Textarea } from '@/components/ui/textarea'

const TEMPLATE = `services:
  web:
    image: nginx:alpine
    labels:
      - traefik.enable=true
      - traefik.http.routers.CHANGE-ME.rule=Host(\`CHANGE-ME.localhost\`)

# Services listed here join the shared network so the root proxy can reach
# them. Anything not listed stays private to this stack.
x-komposer:
  expose: [web]
`

export function NewStack({ onCreated }: { onCreated: () => void }) {
  const [name, setName] = useState('')
  const [description, setDescription] = useState('')
  const [compose, setCompose] = useState(TEMPLATE)
  const [error, setError] = useState<string>()
  const [saving, setSaving] = useState(false)

  const validName = /^[a-z0-9][a-z0-9-]{0,62}$/.test(name)

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setSaving(true)
    const { error } = await api.POST('/api/stacks', {
      body: { name, description, compose: compose.replaceAll('CHANGE-ME', name) },
    })
    setSaving(false)
    if (error) return setError(problem(error))
    onCreated()
    go.stack(name)
  }

  return (
    <form onSubmit={submit}>
      <PageHeader
        title="New stack"
        lede="A stack is its own compose project. It runs and stops independently, and joins the root stack’s network only through the services it exposes."
      />

      <div className="mb-6 grid gap-x-6 gap-y-4 md:grid-cols-[1fr_2fr]">
        <div className="grid content-start gap-1.5">
          <Label htmlFor="name">Name</Label>
          <Input
            id="name"
            value={name}
            onChange={(e) => setName(e.target.value.toLowerCase())}
            placeholder="blog"
            aria-describedby="name-hint"
            aria-invalid={name !== '' && !validName}
            autoFocus
          />
          <Hint id="name-hint" className="mt-0">
            Lowercase letters, digits and dashes. Becomes the folder name and the compose project
            <code> komposer-{name || 'name'}</code>.
          </Hint>
        </div>
        <div className="grid content-start gap-1.5">
          <Label htmlFor="desc">Description</Label>
          <Input
            id="desc"
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder="What runs here"
          />
        </div>
      </div>

      <Label htmlFor="compose" className="mb-1.5">
        compose.yaml
      </Label>
      <Textarea
        id="compose"
        className={editorClass}
        spellCheck={false}
        value={compose}
        onChange={(e) => setCompose(e.target.value)}
        rows={18}
      />

      {error && <ErrorText className="mt-3">{error}</ErrorText>}
      <div className="my-4 flex flex-wrap items-center gap-3">
        <Button type="submit" disabled={!validName || saving}>
          {saving ? 'Creating…' : 'Create stack'}
        </Button>
        <Hint className="mt-0">Nothing starts until you run Up.</Hint>
      </div>
    </form>
  )
}
