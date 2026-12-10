import { Archive, Plus, Shield, TriangleAlert } from 'lucide-react'
import type { StackSummary } from './api/client'
import { health, healthLabel } from './status'
import { Junction } from '@/components/bits'
import { ThemeSwitcher } from '@/components/ThemeSwitcher'
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarMenuSub,
  SidebarMenuSubButton,
  SidebarMenuSubItem,
  SidebarRail,
  useSidebar,
} from '@/components/ui/sidebar'
import { cn } from '@/lib/utils'

// The current page keeps komposer's strong marker: inverted ink, not a tint.
const current =
  'data-[active=true]:bg-sidebar-primary data-[active=true]:text-sidebar-primary-foreground data-[active=true]:hover:bg-sidebar-primary data-[active=true]:hover:text-sidebar-primary-foreground'

// Each child is a short branch off the rail. The last one masks the rail
// below its midpoint, so the rail stops at the last branch rather than
// trailing past it.
const branch =
  "relative before:absolute before:top-1/2 before:-left-2.5 before:w-2.5 before:border-t-2 before:border-rail before:content-[''] last:after:absolute last:after:top-[calc(50%+2px)] last:after:-bottom-px last:after:-left-[12px] last:after:border-l-2 last:after:border-sidebar last:after:content-['']"

/**
 * The sidebar draws the topology: the root stack heads a rail (the shared
 * network) and every other stack branches off it.
 */
export function AppSidebar(props: {
  stacks: StackSummary[]
  dockerError?: string
  current?: string
  page: 'stack' | 'new' | 'firewall' | 'backups'
}) {
  const { isMobile, setOpenMobile, state } = useSidebar()
  const icons = state === 'collapsed' && !isMobile
  // On a phone the sidebar is a sheet: close it once a page is picked.
  const picked = () => isMobile && setOpenMobile(false)
  const root = props.stacks.find((s) => s.root)
  const children = props.stacks.filter((s) => !s.root)
  const creating = props.page === 'new'

  return (
    <Sidebar collapsible="icon" aria-label="Stacks">
      <SidebarHeader className={icons ? 'items-center px-2 pt-6 pb-3' : 'px-4 pt-6 pb-3'}>
        <a href="#/stacks/root" onClick={picked} aria-label="komposer"
          className={cn('text-[1.465rem] font-extrabold tracking-tighter', !icons && 'ml-1')}>
          {icons ? 'k' : 'komposer'}
        </a>
      </SidebarHeader>

      <SidebarContent>
        {props.dockerError &&
          (icons ? (
            <p role="status" className="mx-auto text-destructive" title={`Docker isn’t answering. ${props.dockerError}`}>
              <TriangleAlert className="size-4" aria-hidden />
              <span className="sr-only">Docker isn’t answering, so status is unknown. {props.dockerError}</span>
            </p>
          ) : (
            <p role="status" className="mx-3 rounded-md bg-danger-surface px-3 py-2.5 text-[0.8rem] text-destructive">
              Docker isn’t answering, so status is unknown. {props.dockerError}
            </p>
          ))}

        <SidebarGroup>
          <SidebarGroupLabel>Stacks</SidebarGroupLabel>
          {icons ? (
            <StackIcons stacks={root ? [root, ...children] : children} current={props.current} creating={creating} />
          ) : (
            <SidebarMenu>
              <SidebarMenuItem>
                {root && (
                  <SidebarMenuButton asChild isActive={props.current === root.name} className={cn('h-9 font-semibold', current)}>
                    <StackLink stack={root} onClick={picked} isRoot active={props.current === root.name} />
                  </SidebarMenuButton>
                )}
                <SidebarMenuSub className="mr-0 translate-x-0 border-l-2 border-rail pr-0 pb-0">
                  {children.map((s) => (
                    <SidebarMenuSubItem key={s.name} className={branch}>
                      <SidebarMenuSubButton asChild isActive={props.current === s.name} className={cn('h-8 text-sm', current)}>
                        <StackLink stack={s} onClick={picked} active={props.current === s.name} />
                      </SidebarMenuSubButton>
                    </SidebarMenuSubItem>
                  ))}
                  <SidebarMenuSubItem className={branch}>
                    <SidebarMenuSubButton
                      asChild
                      isActive={creating}
                      className="h-8 border border-dashed border-sidebar-border text-sm text-muted-foreground hover:border-rail hover:bg-transparent hover:text-rail data-[active=true]:border-rail data-[active=true]:bg-transparent data-[active=true]:text-rail [&>svg]:text-current"
                    >
                      <a href="#/new" onClick={picked} aria-current={creating ? 'page' : undefined}>
                        <Plus aria-hidden />
                        <span>New stack</span>
                      </a>
                    </SidebarMenuSubButton>
                  </SidebarMenuSubItem>
                </SidebarMenuSub>
              </SidebarMenuItem>
            </SidebarMenu>
          )}
        </SidebarGroup>

        <SidebarGroup>
          <SidebarGroupLabel>Host</SidebarGroupLabel>
          <SidebarMenu>
            <SidebarMenuItem>
              <SidebarMenuButton asChild isActive={props.page === 'firewall'} tooltip="Firewall" className={current}>
                <a href="#/firewall" onClick={picked} aria-current={props.page === 'firewall' ? 'page' : undefined}>
                  <Shield aria-hidden />
                  <span>Firewall</span>
                </a>
              </SidebarMenuButton>
            </SidebarMenuItem>
            <SidebarMenuItem>
              <SidebarMenuButton asChild isActive={props.page === 'backups'} tooltip="Backups" className={current}>
                <a href="#/backups" onClick={picked} aria-current={props.page === 'backups' ? 'page' : undefined}>
                  <Archive aria-hidden />
                  <span>Backups</span>
                </a>
              </SidebarMenuButton>
            </SidebarMenuItem>
          </SidebarMenu>
        </SidebarGroup>
      </SidebarContent>

      <SidebarFooter className={icons ? 'items-center px-2 pb-4' : 'px-3 pb-4'}>
        <ThemeSwitcher className={cn('w-fit text-muted-foreground', icons && 'size-8 [&>span]:hidden')} />
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}

function StackLink({
  stack,
  active,
  isRoot,
  ...rest
}: { stack: StackSummary; active: boolean; isRoot?: boolean } & React.ComponentProps<'a'>) {
  const h = health(stack.status)
  return (
    // The menu button passes its classes and data attributes (data-active
    // drives the highlight) through asChild, so they all go onto the anchor.
    <a {...rest} href={`#/stacks/${stack.name}`} aria-current={active ? 'page' : undefined}>
      <Junction
        health={h}
        size={isRoot ? 'lg' : 'md'}
        className={cn(active && (h === 'stopped' || h === 'absent') && 'bg-transparent')}
      />
      <span className="truncate">{stack.name}</span>
      <span className="sr-only">{healthLabel[h]}</span>
    </a>
  )
}

/**
 * The collapsed sidebar. A row of identical dots would not say which stack is
 * which, so each stack is two letters with its health on the corner.
 */
function StackIcons(props: { stacks: StackSummary[]; current?: string; creating: boolean }) {
  return (
    <SidebarMenu className="gap-1.5">
      {props.stacks.map((s) => {
        const h = health(s.status)
        const active = props.current === s.name
        return (
          <SidebarMenuItem key={s.name}>
            <SidebarMenuButton
              asChild
              isActive={active}
              tooltip={`${s.name}: ${healthLabel[h]}`}
              className={cn('justify-center border border-sidebar-border font-mono text-xs group-data-[collapsible=icon]:p-0!', current)}
            >
              <a
                href={`#/stacks/${s.name}`}
                aria-label={`${s.name}, ${healthLabel[h]}`}
                aria-current={active ? 'page' : undefined}
              >
                {s.name.slice(0, 2)}
              </a>
            </SidebarMenuButton>
            <Junction
              health={h}
              size="sm"
              className="pointer-events-none absolute -right-1 -bottom-1 ring-2 ring-sidebar"
            />
          </SidebarMenuItem>
        )
      })}
      <SidebarMenuItem>
        <SidebarMenuButton
          asChild
          isActive={props.creating}
          tooltip="New stack"
          className="justify-center border border-dashed border-sidebar-border text-muted-foreground hover:border-rail hover:bg-transparent hover:text-rail data-[active=true]:border-rail data-[active=true]:bg-transparent data-[active=true]:text-rail"
        >
          <a href="#/new" aria-label="New stack" aria-current={props.creating ? 'page' : undefined}>
            <Plus aria-hidden />
          </a>
        </SidebarMenuButton>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
