import { useEffect, useState } from 'react'
import { api, problem, setUnauthorizedHandler, token } from './api/client'
import { usePoll, useRoute } from './hooks'
import { Backups } from './Backups'
import { Firewall } from './Firewall'
import { NewStack } from './NewStack'
import { AppSidebar } from './Sidebar'
import { StackView } from './StackView'
import { ErrorText } from '@/components/bits'
import { ThemeSwitcher } from '@/components/ThemeSwitcher'
import { Button } from '@/components/ui/button'
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { SidebarInset, SidebarProvider, SidebarTrigger } from '@/components/ui/sidebar'

export default function App() {
  const [authed, setAuthed] = useState(() => token.get() !== null)

  useEffect(() => {
    setUnauthorizedHandler(() => {
      token.clear()
      setAuthed(false)
    })
  }, [])

  if (!authed) return <TokenGate onDone={() => setAuthed(true)} />
  return <Console />
}

// shadcn's sidebar saves this cookie but leaves reading it to the app.
const sidebarOpen = !/(?:^|; )sidebar_state=false/.test(document.cookie)

function Console() {
  const route = useRoute()
  const stacks = usePoll(
    async () => {
      const { data, error } = await api.GET('/api/stacks')
      if (error) throw new Error(problem(error))
      return data
    },
    5000,
    [],
  )

  return (
    <SidebarProvider defaultOpen={sidebarOpen}>
      <AppSidebar
        stacks={stacks.data?.stacks ?? []}
        dockerError={stacks.data?.dockerError ?? stacks.error}
        current={route.page === 'stack' ? route.name : undefined}
        page={route.page}
      />
      <SidebarInset className="min-w-0">
        <div className="sticky top-0 z-10 flex h-12 items-center gap-2 bg-background/85 px-3 backdrop-blur md:bg-transparent md:backdrop-blur-none">
          <SidebarTrigger className="text-muted-foreground" />
          <span className="font-extrabold tracking-tighter md:hidden">komposer</span>
        </div>
        <div className="max-w-5xl px-[clamp(1.25rem,4vw,3.5rem)] pt-2 pb-16">
          {route.page === 'new' && <NewStack onCreated={stacks.reload} />}
          {route.page === 'firewall' && <Firewall />}
          {route.page === 'backups' && <Backups />}
          {route.page === 'stack' && (
            <StackView key={route.name} name={route.name} onChanged={stacks.reload} />
          )}
        </div>
      </SidebarInset>
    </SidebarProvider>
  )
}

function TokenGate({ onDone }: { onDone: () => void }) {
  const [value, setValue] = useState('')
  const [error, setError] = useState<string>()
  const [checking, setChecking] = useState(false)

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    setChecking(true)
    token.set(value.trim())
    const res = await api.GET('/api/system')
    setChecking(false)
    if (res.response.status === 401) {
      token.clear()
      setError('That token was rejected. Copy it again from the token file and retry.')
      return
    }
    onDone()
  }

  return (
    <div className="relative grid min-h-screen place-items-center p-6">
      <ThemeSwitcher className="absolute top-4 right-4" />
      <Card className="w-full max-w-[26rem] gap-4 border-t-4 border-t-rail">
        <CardHeader>
          <CardTitle className="text-[1.465rem] font-extrabold tracking-tighter">komposer</CardTitle>
          <CardDescription className="text-[0.9375rem]">
            Paste the API token to continue. Komposer wrote it to <code>data/token</code> on first
            start, or uses <code>KOMPOSER_TOKEN</code> if you set one.
          </CardDescription>
        </CardHeader>
        <CardContent>
          <form onSubmit={submit} className="grid gap-3">
            <div className="grid gap-1.5">
              <Label htmlFor="token">API token</Label>
              <Input
                id="token"
                type="password"
                autoComplete="current-password"
                value={value}
                onChange={(e) => setValue(e.target.value)}
                autoFocus
                aria-invalid={!!error}
              />
            </div>
            {error && <ErrorText className="text-sm">{error}</ErrorText>}
            <Button type="submit" className="w-full" disabled={!value.trim() || checking}>
              {checking ? 'Checking…' : 'Unlock'}
            </Button>
          </form>
        </CardContent>
      </Card>
    </div>
  )
}
