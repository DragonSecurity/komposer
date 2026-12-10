import type { ReactNode } from 'react'
import { Table } from '@/components/ui/table'
import { cn } from '@/lib/utils'
import type { Health } from '@/status'

/** A stack's junction on the network rail, coloured by its health. */
export function Junction({ health, size = 'md', className }: { health: Health; size?: 'sm' | 'md' | 'lg'; className?: string }) {
  return (
    <span
      aria-hidden
      className={cn(
        'inline-block flex-none rounded-full border-2 bg-card',
        size === 'sm' && 'size-2.5',
        size === 'md' && 'size-3',
        size === 'lg' && 'size-[0.95rem] border-[3px]',
        health === 'running' && 'border-running bg-running',
        health === 'partial' && 'border-partial bg-partial',
        health === 'stopped' && 'border-idle',
        health === 'absent' && 'border-dashed border-idle',
        className,
      )}
    />
  )
}

/** Command output: compose logs, operation output, rendered rulesets. */
export function ConsoleOutput({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <pre
      className={cn(
        'm-0 max-h-[32rem] overflow-auto rounded-md bg-console px-4 py-3.5 font-mono text-[0.84rem] leading-relaxed break-words whitespace-pre-wrap text-console-foreground [tab-size:2]',
        className,
      )}
    >
      {children}
    </pre>
  )
}

export function ErrorText({ children, className }: { children: ReactNode; className?: string }) {
  return <p className={cn('text-destructive', className)}>{children}</p>
}

export function Hint({ children, className, id }: { children: ReactNode; className?: string; id?: string }) {
  return (
    <p id={id} className={cn('mt-1.5 text-[0.8rem] text-muted-foreground', className)}>
      {children}
    </p>
  )
}

/** A left-ruled callout: compose warnings, lockout findings, notices. */
export function Callout({ tone, children, className }: { tone: 'warn' | 'danger'; children: ReactNode; className?: string }) {
  return (
    <div
      className={cn(
        'rounded-r-md border-l-[3px] px-3 py-2',
        tone === 'warn' && 'border-partial bg-warn-surface',
        tone === 'danger' && 'border-destructive bg-danger-surface text-destructive',
        className,
      )}
    >
      {children}
    </div>
  )
}

export function PageHeader({ title, lede, children }: { title: ReactNode; lede?: ReactNode; children?: ReactNode }) {
  return (
    <header className="mb-6">
      <div className="flex flex-wrap items-baseline gap-3.5">
        <h1 className="text-[1.831rem] leading-tight font-extrabold tracking-tight">{title}</h1>
      </div>
      {lede && <p className="mt-2 max-w-[60ch] text-[1.172rem] leading-snug text-muted-foreground">{lede}</p>}
      {children}
    </header>
  )
}

/** An editor for compose.yaml and .env: monospace, no wrapping. */
export const editorClass =
  'min-h-[24rem] resize-y overflow-x-auto bg-card px-4 py-3.5 font-mono text-[0.84rem] leading-relaxed whitespace-pre [tab-size:2] md:text-[0.84rem]'

/** Tables sit on a card so they read as one object against the page. */
export function DataTable({ children, className }: { children: ReactNode; className?: string }) {
  return (
    <div className={cn('overflow-hidden rounded-md border bg-card', className)}>
      <Table>{children}</Table>
    </div>
  )
}

export function Empty({ children }: { children: ReactNode }) {
  return <p className="py-8 text-muted-foreground">{children}</p>
}

