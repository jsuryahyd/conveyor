import {lazy, Ref, Suspense, useEffect, useRef, useState} from 'react'
import {ActionIcon, Anchor, Badge, Box, Breadcrumbs, CloseButton, Code, CopyButton, Divider, Kbd, Paper, Popover, Tabs, TextInput, Timeline, Title, Tooltip} from '@mantine/core'
import {Button, Clickable, ClickableCode, Group, Modal, Stack, Text} from './ui'
import {useLocalStorage} from '@mantine/hooks'
import {IconAbc, IconSitemap, IconArrowDown, IconArrowUp, IconClock, IconFlame, IconHash, IconPencil, IconSearch, IconTerminal, IconX, IconLayoutSidebarRightCollapse, IconLayoutSidebarRightExpand, IconMessage, IconPlayerPlay, IconRepeat} from '@tabler/icons-react'
import {Actions, GetTask, PreviewBrief, QueueStatus, RunLog, SendQueuedNow, SetTaskDescription, Stop, TakeQueuedComment, TermStart} from '../wailsjs/go/ui/App'
import {core, store, ui} from '../wailsjs/go/models'
import {Card, CommentBox, Edits, Message, Nav, StatusBadge, Time, View, errMsg} from './components'
import {Markdown, MarkdownEditor, TaskKey} from './markdown'
import {Decisions} from './decisions'
import {Relations} from './relations'
import {TaskSidebar} from './workspace'
import {fmtDuration, fmtK, listTasks, prNumbers, useData} from './util'

const TermDock = lazy(() => import('./terminals'))

const COLUMNS = [['backlog', 'Backlog'], ['todo', 'Todo'], ['running', 'Running'], ['needs_you', 'Waiting on you'], ['done', 'Done (7d)'], ['cancelled', 'Cancelled (7d)'], ['archived', 'Archived']]
const FOCUS_ORDER = ['needs_you', 'review', 'failed', 'running', 'todo']
// Focus: what is waiting on you first (the agent spoke last, or it failed), newest message first; then the rest by newest message.
const lastAt = (c: ui.TaskCard) => Date.parse(c.lastMsgAt || c.updatedAt)
const waiting = (c: ui.TaskCard) => c.status === 'needs_you' || c.status === 'review' || c.status === 'failed' ? 0 : 1
const WEEK = 7 * 24 * 3600 * 1000
const ARCHIVE = ['done', 'cancelled', 'archived'] // collapsed until opened; archived (parked) never ages out

// Board sorts; `desc` is the direction a fresh pick starts in. Clicking the active sort flips it.
const SORTS: {by: string; label: string; icon: typeof IconClock; desc: boolean; cmp: (a: ui.TaskCard, b: ui.TaskCard) => number}[] = [
    {by: 'priority', label: 'Priority', icon: IconFlame, desc: true, cmp: (a, b) => a.priority - b.priority},
    {by: 'updated', label: 'Updated', icon: IconClock, desc: true, cmp: (a, b) => Date.parse(a.updatedAt) - Date.parse(b.updatedAt)},
    {by: 'key', label: 'Key', icon: IconHash, desc: false, cmp: (a, b) => a.key.localeCompare(b.key, undefined, {numeric: true})},
    {by: 'title', label: 'Title', icon: IconAbc, desc: false, cmp: (a, b) => a.title.localeCompare(b.title)},
]
const REPO_COLORS = ['blue', 'grape', 'teal', 'orange', 'pink', 'cyan', 'lime', 'violet', 'red', 'indigo']

export function Board({nav, q, setQ, search, link}: {nav: Nav; q: string; setQ: (q: string) => void; search: Ref<HTMLInputElement>; link: View}) {
    const {data, error} = useData(listTasks, [])
    const [open, setOpen] = useState<string[]>([])
    const [sort, setSort] = useLocalStorage({key: 'board-sort', defaultValue: {by: 'priority', desc: true}})
    const [savedRepos, saveRepos] = useLocalStorage<string[]>({key: 'board-repos', defaultValue: []})
    const [savedLabels, saveLabels] = useLocalStorage<string[]>({key: 'board-labels', defaultValue: []})
    // Deep-link filters (Epics nav, palette) live in plain state so they do not stick across launches; filters clicked on the board are saved.
    const [deep, setDeep] = useState<{repos: string[]; labels: string[]} | null>(null)
    const picked = deep ? deep.repos : savedRepos
    const pickedLabels = deep ? deep.labels : savedLabels
    const setPicked = (v: string[]) => { saveRepos(v); setDeep(d => d && {...d, repos: v}) }
    const setPickedLabels = (v: string[]) => { saveLabels(v); setDeep(d => d && {...d, labels: v}) }
    useEffect(() => { // deep link from the palette: show only that label or repo
        if (!link.label && !link.repo) return
        setQ(''); setDeep({labels: link.label ? [link.label] : [], repos: link.repo ? [link.repo] : []})
    }, [link]) // a new view object per palette pick, so re-picking the same label re-applies it
    if (error) return <Text tone="danger">{error}</Text>
    const shut = (s: string) => ARCHIVE.includes(s) && !open.includes(s)
    const toggle = (s: string) => setOpen(o => o.includes(s) ? o.filter(x => x !== s) : [...o, s])
    const all = data ?? []
    const repoCount = new Map<string, number>()
    all.forEach(c => c.repos.forEach(r => repoCount.set(r, (repoCount.get(r) ?? 0) + 1)))
    const repos = [...repoCount.keys()].sort()
    const repoColor = (r: string) => REPO_COLORS[repos.indexOf(r) % REPO_COLORS.length] // by sorted position: distinct up to 10 repos
    const sel = picked.filter(r => repoCount.has(r)) // a remembered repo that no longer has tasks must not hide everything
    const flip = (r: string) => setPicked(sel.includes(r) ? sel.filter(x => x !== r) : [...sel, r])
    const labelCount = new Map<string, number>()
    all.forEach(c => c.labels.forEach(l => labelCount.set(l, (labelCount.get(l) ?? 0) + 1)))
    const selL = pickedLabels.filter(l => labelCount.has(l))
    const flipL = (l: string) => setPickedLabels(selL.includes(l) ? selL.filter(x => x !== l) : [...selL, l])
    const s = SORTS.find(x => x.by === sort.by) ?? SORTS[0]
    const needle = q.toLowerCase()
    // Array.sort is stable, so ties keep the server order (priority desc, created asc).
    const cards = all
        .filter(c => (!needle || (c.key + ' ' + c.title + ' ' + prNumbers(c.prUrls).join(' ')).toLowerCase().includes(needle)) && (!sel.length || c.repos.some(r => sel.includes(r))) && (!selL.length || c.labels.some(l => selL.includes(l))))
        .sort((a, b) => sort.desc ? s.cmp(b, a) : s.cmp(a, b))
    const filtered = !!needle || sel.length > 0 || selL.length > 0
    const cols = [...COLUMNS]
    if (cards.some(c => c.status === 'failed')) cols.splice(4, 0, ['failed', 'Failed'])
    return (<Stack gap="sm">
        <Paper withBorder radius="md" px="sm" py={6} className="find-box">
            <Group gap="sm" wrap>
                <TextInput ref={search} variant="unstyled" size="sm" placeholder="Find a task…" w={200} leftSection={<IconSearch size={16}/>}
                           rightSection={q ? <CloseButton size="sm" aria-label="Clear search" onClick={() => setQ('')}/> : <Kbd size="xs">/</Kbd>}
                           value={q} onChange={e => setQ(e.target.value)} onKeyDown={e => e.key === 'Escape' && (setQ(''), e.currentTarget.blur())}/>
                <Divider orientation="vertical"/>
                <Group gap={2} wrap={false} role="group" aria-label="Sort">
                    {SORTS.map(({by, label, icon: Icon, desc}) => {
                        const on = by === s.by
                        const Arrow = sort.desc ? IconArrowDown : IconArrowUp
                        return (
                            <Tooltip key={by} label={on ? 'Click to reverse' : 'Sort by ' + label.toLowerCase()}>
                                <Button size="sm" compact variant={on ? 'soft' : 'ghost'} tone={on ? undefined : 'muted'} aria-pressed={on}
                                        icon={<Icon size={14}/>} trailing={on ? <Arrow size={12}/> : undefined}
                                        onClick={() => setSort(on ? {by, desc: !sort.desc} : {by, desc})}>{label}</Button>
                            </Tooltip>
                        )
                    })}
                </Group>
                {repos.length > 1 && <>
                    <Divider orientation="vertical"/>
                    <Group gap={6} wrap role="group" aria-label="Repos" style={{flex: 1}}>
                        {repos.map(r => {
                            const on = sel.includes(r)
                            return (
                                <Badge key={r} component="button" size="lg" radius="md" color={repoColor(r)} variant={on ? 'filled' : 'outline'}
                                       aria-pressed={on} title={on ? 'Hide ' + r + ' filter' : 'Only ' + r + ' (click more to combine)'}
                                       style={{cursor: 'pointer', textTransform: 'none'}}
                                       leftSection={<Box w={6} h={6} style={{borderRadius: '50%', background: on ? 'currentColor' : `var(--mantine-color-${repoColor(r)}-6)`}}/>}
                                       onClick={() => flip(r)}>{r} · {repoCount.get(r)}</Badge>
                            )
                        })}
                    </Group>
                </>}
                {selL.length > 0 && <>
                    <Divider orientation="vertical"/>
                    <Group gap={6} wrap role="group" aria-label="Labels">
                        {selL.map(l => (
                            <Badge key={l} component="button" size="lg" radius="md" color="gray" variant="filled" aria-pressed
                                   title={'Hide ' + l + ' filter'} rightSection={<IconX size={12}/>}
                                   style={{cursor: 'pointer', textTransform: 'none'}} onClick={() => flipL(l)}>{l} · {labelCount.get(l)}</Badge>
                        ))}
                    </Group>
                </>}
                {filtered && <Group gap={6} wrap={false} style={{marginLeft: 'auto'}}>
                    <Badge size="lg" radius="md" color="yellow" variant="light" style={{textTransform: 'none'}}>Filtered: {[...selL, ...sel, ...(needle ? ['"' + q + '"'] : [])].join(', ')}</Badge>
                    <Text size="xs" tone="muted">{cards.length} of {all.length}</Text>
                    <Button size="xs" compact variant="ghost" tone="muted" icon={<IconX size={12}/>} onClick={() => { setQ(''); setPicked([]); setPickedLabels([]) }}>Clear</Button>
                </Group>}
            </Group>
        </Paper>
        <Box style={{display: 'grid', gridTemplateColumns: cols.map(([s]) => shut(s) ? '36px' : 'minmax(180px, 1fr)').join(' '), gap: 'var(--mantine-spacing-sm)', alignItems: 'start', overflowX: 'auto'}}>
            {cols.map(([s, label]) => {
                let list = cards.filter(c => c.status === s || (s === 'needs_you' && c.status === 'review')) // one column: blocked and ready-to-check
                if (ARCHIVE.includes(s) && s !== 'archived') list = list.filter(c => Date.now() - Date.parse(c.updatedAt) < WEEK)
                if (shut(s)) return (
                    <Clickable key={s} title={'Show ' + label}
                           style={{background: 'var(--mantine-color-default-hover)', borderRadius: 'var(--mantine-radius-md)', minHeight: 120, writingMode: 'vertical-rl', padding: '12px 0', display: 'flex', alignItems: 'center', gap: 6}} onActivate={() => toggle(s)}>
                        <Text size="sm" weight={600}>{label}</Text>
                        <Text size="xs" tone="muted">{list.length}</Text>
                    </Clickable>
                )
                return (
                    <Paper key={s} bg="var(--mantine-color-default-hover)" p="xs" radius="md" mih={120}>
                        <Clickable style={{display: 'flex', alignItems: 'center', gap: 'var(--mantine-spacing-xs)', marginBottom: 'var(--mantine-spacing-xs)', padding: '0 4px'}}
                               title={ARCHIVE.includes(s) ? 'Collapse' : undefined} onActivate={ARCHIVE.includes(s) ? () => toggle(s) : undefined}>
                            <Text size="sm" weight={600}>{label}</Text>
                            <Text size="xs" tone="muted">{list.length}</Text>
                        </Clickable>
                        <Stack gap="xs">{list.map(c => <Card key={c.key} c={c} nav={nav} showPR={!!needle} onLabel={l => !selL.includes(l) && setPickedLabels([...selL, l])}/>)}</Stack>
                    </Paper>
                )
            })}
        </Box>
    </Stack>)
}

/** Body of the Focus popup (App owns the <Modal>, see NewTask): what is waiting on you, each card showing only the last message. Preview opens the task page in a nested modal. */
export function Focus({nav, onClose}: {nav: Nav; onClose: () => void}) {
    const {data, error} = useData(listTasks, [])
    const [peek, setPeek] = useState('')
    const go: Nav = v => { onClose(); nav(v) } // leaving for the task page also closes the popup
    const rows = (data ?? [])
        .filter(c => FOCUS_ORDER.includes(c.status))
        .sort((a, b) => waiting(a) - waiting(b) || lastAt(b) - lastAt(a) || a.priority - b.priority)
    return <>
            {error && <Text tone="danger">{error}</Text>}
            {!error && rows.length === 0 && <Text tone="muted">Nothing needs you.</Text>}
            <Stack>
                {rows.map(c => (
                    <Paper key={c.key} withBorder p="md" radius="md">
                        <Stack gap="xs">
                            <Group wrap={false}>
                                <StatusBadge status={c.status}/>
                                <Text size="sm" weight={600}>{c.key}</Text>
                                <Text size="sm" clamp={1} style={{flex: 1}}>{c.title}</Text>
                                <Text size="xs" tone="muted">{c.lastMsgBy ? c.lastMsgBy + ' · ' : ''}<Time iso={c.lastMsgAt || c.updatedAt}/></Text>
                            </Group>
                            {c.lastSummary && <Box mah={80} style={{overflow: 'hidden'}}><Markdown c="dimmed">{c.lastSummary}</Markdown></Box>}
                            <Group gap="xs">
                                <Button variant="secondary" size="xs" compact onClick={() => setPeek(c.key)}>Preview</Button>
                                <Button variant="secondary" size="xs" compact onClick={() => go({name: 'task', key: c.key})}>Open task</Button>
                            </Group>
                        </Stack>
                    </Paper>
                ))}
            </Stack>
        <TaskPreview k={peek} onClose={() => setPeek('')} nav={go}/>
    </>
}

/** The task page in a modal ("" = closed), so agent/model/skills edit in place; navigating away from it closes the modal. */
export function TaskPreview({k, onClose, nav}: {k: string; onClose: () => void; nav: Nav}) {
    return (
        <Modal opened={!!k} onClose={onClose} size="min(1200px, 96vw)" compact title={k}>
            {k && <TaskPage k={k} height="calc(100vh - 140px)" nav={nav}/>}
        </Modal>
    )
}

type Item = {t: string; run?: store.Run; comment?: store.Comment; check?: store.Event}

const Criteria = ({text}: {text: string}) => <Markdown>{text}</Markdown>

const secs = (n: number) => (n < 60 ? n + 's' : Math.floor(n / 60) + 'm ' + (n % 60) + 's')

/** Chat log of a run's Claude session: polls while the run is active, once on demand after. onStop, when given, offers a confirmed "Stop run" link beside the timer; onTerm an unconfirmed "Open terminal" link. */
function SessionLog({run, onStop, onTerm}: {run: store.Run; onStop?: () => void; onTerm?: () => void}) {
    const active = run.status === 'launching' || run.status === 'running'
    const [open, setOpen] = useState(false)
    const [entries, setEntries] = useState<core.RunLog['entries']>([])
    const [err, setErr] = useState('')
    const [now, setNow] = useState(Date.now())
    const after = useRef(0)
    const box = useRef<HTMLDivElement>(null)
    const show = active || open
    useEffect(() => {
        if (!show) return
        let stop = false
        const poll = () => RunLog(run.id, after.current).then(l => {
            if (stop) return
            after.current = l.next
            setErr('')
            if (l.entries.length) setEntries(e => [...e, ...l.entries])
        }, e => { if (!stop) setErr(String(e)) })
        poll()
        if (!active) return () => { stop = true }
        const p = setInterval(poll, 2000), c = setInterval(() => setNow(Date.now()), 1000)
        return () => { stop = true; clearInterval(p); clearInterval(c) }
    }, [run.id, show, active])
    useEffect(() => { box.current?.scrollTo({top: box.current.scrollHeight}) }, [entries])
    const lastTool = [...entries].reverse().find(e => e.kind === 'tool')
    return (
        <Stack gap={6} style={{marginTop: 'var(--mantine-spacing-xs)'}}>
            {active ? (
                <Group gap="xs" wrap={false}>
                    <span className="pulse"/>
                    {/* Fixed parts never shrink/wrap; only the last-tool text below takes the remaining space and truncates. */}
                    <Text size="sm" style={{flexShrink: 0, whiteSpace: 'nowrap'}}>Working · {secs(Math.max(0, Math.round((now - Date.parse(run.started_at)) / 1000)))}</Text>
                    {onTerm && <Anchor component="button" size="sm" underline="hover" style={{flexShrink: 0, whiteSpace: 'nowrap'}} onClick={onTerm}>Open terminal</Anchor>}
                    {onStop && (
                        <Popover withArrow shadow="md" position="bottom-start">
                            <Popover.Target><Anchor component="button" size="sm" underline="hover" style={{flexShrink: 0, whiteSpace: 'nowrap'}}>Stop run</Anchor></Popover.Target>
                            <Popover.Dropdown>
                                <Text size="sm" style={{marginBottom: 10}}>End this session? The agent stops now.</Text>
                                <Button size="xs" compact tone="danger" onClick={onStop}>Stop run</Button>
                            </Popover.Dropdown>
                        </Popover>
                    )}
                    {lastTool && <Text size="xs" tone="muted" truncate style={{flex: 1, minWidth: 0}}>· {lastTool.text}</Text>}
                </Group>
            ) : (
                <Button style={{width: "fit-content"}} variant="ghost" size="xs" compact onClick={() => setOpen(!open)}>{open ? 'Hide session' : 'Show session'}</Button>
            )}
            {err && <Text size="xs" tone="muted">{err}</Text>}
            {show && entries.length > 0 && (
                <Paper withBorder p="xs" radius="md" mah={320} style={{overflowY: 'auto'}} ref={box}>
                    {entries.map((e, i) => (
                        e.kind === 'tool'
                            ? <Code key={i} block bg="transparent" c="dimmed" style={{whiteSpace: 'pre-wrap', wordBreak: 'break-word'}}>{e.text}</Code>
                            : e.kind === 'user'
                                ? <Text key={i} size="sm" weight={600} style={{whiteSpace: 'pre-wrap', wordBreak: 'break-word'}}>{e.text}</Text>
                                : <Markdown key={i}>{e.text}</Markdown>
                    ))}
                </Paper>
            )}
        </Stack>
    )
}

/** The task description; the pencil edits it in any status, the pager shows earlier versions (dashed border; not persisted). */
function Description({t, reload}: {t: store.Task; reload: () => void}) {
    const [draft, setDraft] = useState<string | null>(null)
    const [busy, setBusy] = useState(false)
    const [ver, setVer] = useState<number | null>(null) // null shows the current description
    const old = ver === null ? undefined : t.description_edits?.[ver]
    const body = old ? old.body : t.description
    if (draft !== null) {
        const save = () => {
            setBusy(true)
            SetTaskDescription(t.key, draft).then(() => { setDraft(null); setVer(null); reload() }).catch(errMsg).finally(() => setBusy(false))
        }
        return (
            <Stack gap={4}>
                <MarkdownEditor minRows={4} value={draft} onChange={setDraft} onSubmit={save} submitLabel="Save" submitting={busy} attachKey={t.key}/>
                <Button variant="secondary" size="sm" compact style={{alignSelf: 'flex-start'}} onClick={() => setDraft(null)}>Cancel</Button>
            </Stack>
        )
    }
    return (
        <Paper withBorder p="md" radius="md" pos="relative" style={old ? {borderStyle: 'dashed'} : undefined}>
            <div style={{position: 'absolute', top: 8, right: 8, display: 'flex', alignItems: 'center', gap: 4}}>
                {!!t.description_edits?.length && <Edits edits={t.description_edits} i={ver} setI={setVer}/>}
                <ActionIcon variant="subtle" color="gray" size="sm" aria-label="Edit description" onClick={() => setDraft(t.description)}>
                    <IconPencil size={14}/>
                </ActionIcon>
            </div>
            <Markdown c={body ? undefined : 'dimmed'}>{body || '(no description)'}</Markdown>
        </Paper>
    )
}

export function TaskPage({k, nav, height = 'calc(100vh - 2 * var(--mantine-spacing-md))'}: {k: string; nav: Nav; height?: string}) {
    const {data: d, error, reload} = useData(() => GetTask(k), [k])
    const [added, setAdded] = useState<ui.TermInfo>()
    const [restored, setRestored] = useState<{body: string}>()
    const [side, setSide] = useLocalStorage({key: 'task-sidebar', defaultValue: true})
    const [titleGone, setTitleGone] = useState(false)
    // A question is answered in the session itself: needs_you offers a way into the live session's terminal.
    const needsYou = d?.task.status === 'needs_you'
    const {data: queue} = useData(() => QueueStatus(), [d?.comments.length, d?.runs.length])
    const live = ['launching', 'running'].includes(d?.runs[d.runs.length - 1]?.status ?? '')
    const {data: actions} = useData(() => needsYou || live ? Actions(k) : Promise.resolve([]), [k, needsYou, live, d?.runs.length])
    const runs = d?.runs ?? []
    const latest = runs[runs.length - 1]
    const isAgy = latest?.runner === 'agy' || d?.task.runner === 'agy'
    const attach = actions?.find(a => a.kind === 'attach' || (isAgy && a.kind === 'resume'))
    // Gated on needsYou: `actions` keeps its last value until the refetch lands, so without it the button lingers after the answer.
    const open = () => attach && TermStart(k, attach.kind, attach.repo).then(setAdded).catch(errMsg)
    const termLabel = attach?.kind === 'resume' ? 'Resume in terminal' : 'Answer in terminal'
    const answer = needsYou && attach && <Button id="answer-inline" size="sm" compact icon={<IconTerminal size={14}/>} onClick={open}>{termLabel}</Button>
    // Floating twin: opens the terminal too; scrollIntoView 'nearest' is a no-op when the inline button is already visible.
    const floatingAnswer = needsYou && attach && <Button variant="secondary" size="sm" compact icon={<IconTerminal size={14}/>}
        onClick={() => { open(); document.getElementById('answer-inline')?.scrollIntoView({behavior: 'smooth', block: 'nearest'}) }}>{termLabel}</Button>
    // Live run: attach without ending it; an error only toasts, the run is never touched.
    const watch = !needsYou && live && !isAgy && attach?.kind === 'attach' ? open : undefined
    if (error) return <Text tone="danger">{error}</Text>
    if (!d) return <Text tone="muted">Loading…</Text>
    const t = d.task
    // Takes the queued message out of the thread and drops its text into the editor.
    const edit = (id: number) => TakeQueuedComment(k, id).then(body => setRestored({body}), errMsg).finally(reload)
    const sendNow = () => SendQueuedNow(k).catch(errMsg).finally(reload)
    const stop = () => Stop(k).catch(errMsg).finally(reload)
    const items: Item[] = [
        ...d.runs.map((run): Item => ({t: run.started_at, run})),
        ...d.comments.map((comment): Item => ({t: comment.created_at, comment})),
        ...(d.checks ?? []).map((check): Item => ({t: check.created_at, check})),
    ].sort((a, b) => (a.t < b.t ? -1 : a.t > b.t ? 1 : a.run ? -1 : 1))
    const runNo = new Map(d.runs.map((r, i) => [r.id, i + 1]))
    return (
        // Only the thread scrolls: the comment box, sidebar and terminal dock stay put.
        <TaskKey.Provider value={t.key}>
        <Box style={{display: 'flex', flexDirection: 'column', height}}>
        <Box style={{flex: 1, minHeight: 0, display: 'grid', gridTemplateColumns: `minmax(0, 1fr) ${side ? '300px' : 'auto'}`, gap: side ? 'var(--mantine-spacing-xl)' : 'var(--mantine-spacing-xs)'}}>
            <Stack gap="sm" style={{minHeight: 0}}>
                <Group justify="between" wrap={false} style={{flex: 'none'}}>
                <Breadcrumbs style={{flex: 'none', flexWrap: 'nowrap'}}>
                    {/* A <button> anchor stays keyboard-focusable; only the underline is dropped. */}
                    <Anchor size="sm" component="button" underline="never" onClick={() => nav({name: 'board'})}>Board</Anchor>
                    <CopyButton value={t.key}>{({copied, copy}) => (
                        <Tooltip label={copied ? 'Copied' : 'Click to copy'}>
                            <Text size="sm" as="button" type="button" onClick={copy} style={{cursor: 'pointer', background: 'none', border: 0, padding: 0, color: 'inherit', flex: 'none'}}>{t.key}</Text>
                        </Tooltip>
                    )}</CopyButton>
                    {titleGone && <Text size="sm" tone="muted" truncate>{t.title}</Text>}
                </Breadcrumbs>
                <Tooltip label="Epic view (e)"><ActionIcon variant="subtle" color="gray" aria-label="Epic view" onClick={() => nav({name: 'epic', key: t.key})}><IconSitemap size={18}/></ActionIcon></Tooltip>
                </Group>
                <ScrollBox floating={floatingAnswer}>
                    <Stack>
                        <WatchedTitle onGone={setTitleGone}>{t.title}</WatchedTitle>
                        <Description t={t} reload={reload}/>
                        <Relations k={t.key} status={t.status} rel={d.relations} nav={nav} reload={reload}/>
                        <DetailTabs k={t.key} criteria={latest?.criteria} nav={nav}/>
                        <Title order={5}>Thread</Title>
                        <Timeline bulletSize={24} lineWidth={2}>
                            {items.map(it => it.run ? (
                                <Timeline.Item key={'r' + it.run.id} id={'run-' + it.run.id} bullet={<IconPlayerPlay size={12}/>}
                                               title={`Run ${runNo.get(it.run.id)} · ${it.run.mode}`}>
                                    <Text size="xs" tone="muted">
                                        {it.run.session_id && (sid => <><CopyButton value={sid}>{({copied, copy}) => (
                                            <Tooltip label={copied ? 'Copied' : `Click to copy ${sid}`}><ClickableCode onActivate={copy}>{sid.slice(0, 8)}</ClickableCode></Tooltip>
                                        )}</CopyButton> · </>)(it.run.session_id)}{it.run.api_calls} calls · {fmtK(it.run.ctx_peak)} peak · {fmtDuration(it.run.started_at, it.run.ended_at)} · <Time iso={it.run.started_at}/>
                                    </Text>
                                    <SessionLog run={it.run} onStop={it.run.kind !== 'interactive' ? stop : undefined} onTerm={it.run === latest && it.run.kind !== 'interactive' ? watch : undefined}/>
                                    {it.run === latest && answer && <Box mt="xs">{answer}</Box>}
                                </Timeline.Item>
                            ) : it.check ? (
                                // Stop hook's completion check sent the session back to work; its reply was held, so say why here.
                                <Timeline.Item key={'e' + it.check.id} bullet={<IconRepeat size={12}/>}
                                               title={`Run ${runNo.get([...d.runs].reverse().find(r => r.started_at <= it.check!.created_at)?.id ?? 0) ?? '?'} · completion check sent the session back`}>
                                    <Text size="xs" tone="muted">The run tried to finish, but Conveyor found work left; that reply was held and the session kept going. <Time iso={it.check.created_at}/></Text>
                                    <Box component="ul" m={0} pl="md">{it.check.detail.split('; ').map((g, i) => <li key={i}><Text size="xs">{g}</Text></li>)}</Box>
                                </Timeline.Item>
                            ) : (
                                <Timeline.Item key={'c' + it.comment!.id} bullet={<IconMessage size={12}/>}>
                                    <Message m={it.comment!} onEdit={it.comment!.author === 'human' && !it.comment!.consumed_by_run_id ? () => edit(it.comment!.id) : undefined} onSendNow={it.comment!.author === 'human' && !it.comment!.consumed_by_run_id ? sendNow : undefined} queue={queue}/>
                                </Timeline.Item>
                            ))}
                        </Timeline>
                    </Stack>
                </ScrollBox>
                <Box style={{flex: 'none'}}><CommentBox k={t.key} onDone={reload} restored={restored}/></Box>
            </Stack>
            <Box mih={0} style={{overflowY: 'auto'}}>
                <Group justify="end" style={{marginBottom: 4}}>
                    <ActionIcon variant="subtle" color="gray" aria-label={side ? 'Hide details' : 'Show details'} title={side ? 'Hide details' : 'Show details'} onClick={() => setSide(!side)}>
                        {side ? <IconLayoutSidebarRightCollapse size={18}/> : <IconLayoutSidebarRightExpand size={18}/>}
                    </ActionIcon>
                </Group>
                {side && <TaskSidebar t={t} by={d.creator} runs={d.runs} reload={reload} onTerm={setAdded}/>}
            </Box>
        </Box>
        <Box mx="calc(-1 * var(--mantine-spacing-md))" mb="calc(-1 * var(--mantine-spacing-md))" mt="md" style={{flex: 'none'}}>
            <Suspense fallback={null}><TermDock k={t.key} added={added}/></Suspense>
        </Box>
        </Box>
        </TaskKey.Provider>
    )
}

/** Acceptance criteria, decisions and brief as tabs. keepMounted={false} unmounts hidden panels, so each fetches only while shown and its DOM is freed on switch. */
function DetailTabs({k, criteria, nav}: {k: string; criteria?: string; nav: Nav}) {
    return (
        <Tabs defaultValue={criteria ? 'criteria' : 'decisions'} keepMounted={false}>
            <Tabs.List mb="xs">
                {criteria && <Tabs.Tab value="criteria">Acceptance criteria</Tabs.Tab>}
                <Tabs.Tab value="decisions">Decisions &amp; Findings</Tabs.Tab>
                <Tabs.Tab value="brief">Brief</Tabs.Tab>
            </Tabs.List>
            {criteria && <Tabs.Panel value="criteria"><Criteria text={criteria}/></Tabs.Panel>}
            <Tabs.Panel value="decisions"><Decisions k={k}/></Tabs.Panel>
            <Tabs.Panel value="brief"><Brief k={k} nav={nav}/></Tabs.Panel>
        </Tabs>
    )
}

/** BRIEF.md as the next launch would write it (brief.Build, the same renderer as the file), plus a link to the prompt preview in Settings. */
function Brief({k, nav}: {k: string; nav: Nav}) {
    const {data, error} = useData(() => PreviewBrief(k), [k])
    if (error) return <Text tone="danger">{error}</Text>
    return (
        <Stack gap="xs">
            <Anchor size="sm" component="button" style={{alignSelf: 'start'}} onClick={() => nav({name: 'settings', label: 'Prompts', task: k})}>Show the launch prompt</Anchor>
            {data ? <Markdown>{data.brief}</Markdown> : <Text tone="muted">Loading…</Text>}
        </Stack>
    )
}

/** Task title that reports whether it has scrolled out of view (IntersectionObserver accounts for the ScrollBox's overflow clipping). */
function WatchedTitle({children, onGone}: {children: React.ReactNode; onGone: (gone: boolean) => void}) {
    const el = useRef<HTMLHeadingElement>(null)
    useEffect(() => {
        const io = new IntersectionObserver(([e]) => onGone(!e.isIntersecting))
        io.observe(el.current!)
        return () => { io.disconnect(); onGone(false) }
    }, [onGone])
    return <Title order={3} ref={el}>{children}</Title>
}

/** Scrolling column with floating jump-to-top / jump-to-bottom buttons, shown only when there is somewhere to go. */
function ScrollBox({children, floating}: {children: React.ReactNode; floating?: React.ReactNode}) {
    const el = useRef<HTMLDivElement>(null)
    const [pos, setPos] = useState({top: true, bottom: true})
    const update = () => {
        const e = el.current
        if (e) setPos({top: e.scrollTop < 40, bottom: e.scrollHeight - e.scrollTop - e.clientHeight < 40})
    }
    useEffect(() => {
        const ro = new ResizeObserver(update)
        if (el.current) { ro.observe(el.current); if (el.current.firstElementChild) ro.observe(el.current.firstElementChild) }
        return () => ro.disconnect()
    }, [])
    const go = (top: number) => el.current?.scrollTo({top, behavior: 'smooth'})
    // Cmd+Up/Down jump to top/bottom unless a field is focused or another handler claimed the key.
    // refactor: fold into one hotkey registry with App.tsx's onKey.
    useEffect(() => {
        const onKey = (e: KeyboardEvent) => {
            if (!e.metaKey || e.shiftKey || e.altKey || e.ctrlKey || e.defaultPrevented) return
            if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return
            if ((e.target as HTMLElement).closest('input,textarea,select,[contenteditable]:not([contenteditable="false"])')) return
            const dlg = document.querySelector('[role=dialog]') // a modal (e.g. TaskPreview) owns the key; the page under it stays put
            if (dlg && !dlg.contains(el.current)) return
            e.preventDefault()
            go(e.key === 'ArrowUp' ? 0 : el.current!.scrollHeight)
        }
        window.addEventListener('keydown', onKey)
        return () => window.removeEventListener('keydown', onKey)
    }, [])
    return (
        <Box pos="relative" style={{flex: 1, minHeight: 0}}>
            <Box ref={el} onScroll={update} h="100%" pr="xs" style={{overflowY: 'auto'}}>{children}</Box>
            <Stack gap={4} align="end" style={{position: 'absolute', right: 16, bottom: 8}}>
                {floating}
                {!pos.top && <ActionIcon variant="default" radius="xl" size="lg" aria-label="Scroll to top" onClick={() => go(0)}><IconArrowUp size={16}/></ActionIcon>}
                {!pos.bottom && <ActionIcon variant="default" radius="xl" size="lg" aria-label="Scroll to bottom" onClick={() => go(el.current!.scrollHeight)}><IconArrowDown size={16}/></ActionIcon>}
            </Stack>
        </Box>
    )
}
