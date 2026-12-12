import {createContext, lazy, Suspense, useRef, useState} from 'react'
import {ActionIcon, Box, Popover, SegmentedControl, Textarea, Tooltip, Typography} from '@mantine/core'
import {Button, Group, Stack, Text} from './ui'
import {IconBold, IconCode, IconItalic, IconLink, IconList, IconListCheck} from '@tabler/icons-react'
import {Complete, SaveAttachment, SaveClipboardImage, ShowError} from '../wailsjs/go/ui/App'
import {core} from '../wailsjs/go/models'
import {escapeRe, load, useKeyPrefix} from './paletteCache'
import type {Nav} from './components'

/** The task whose repos @file mentions in rendered markdown resolve against; '' = not clickable. */
export const TaskKey = createContext('')

/** Navigates the app; lets rendered task keys open their task. No-op outside App. */
export const NavContext = createContext<Nav>(() => {})

const MdRender = lazy(() => import('./md-render'))

const toBase64 = (f: File) => new Promise<string>((ok, no) => {
    const r = new FileReader()
    r.onload = () => ok(String(r.result).split(',')[1] ?? '')
    r.onerror = () => no(r.error)
    r.readAsDataURL(f)
})

/** Renders GitHub-flavoured markdown; raw HTML stays escaped (react-markdown default). */
export function Markdown({children, c}: {children: string; c?: string}) {
    return (
        <Typography fz="sm" c={c} className="md" style={{wordBreak: 'break-word'}}>
            <Suspense fallback={<span style={{whiteSpace: 'pre-wrap'}}>{children}</span>}><MdRender>{children}</MdRender></Suspense>
        </Typography>
    )
}

const NONE: string[] = []
type Edit = {value: string; start: number; end: number}
const LIST_LINE = /^\s*([-*+]|\d+\.)\s/

let uploads = 0

/** Matches the @file, /command or task key prefix (e.g. CV-) being typed just before the caret. */
const trigger = (keyPrefix: string) => new RegExp(`(^|\\s)(@|\\/${keyPrefix && '|' + escapeRe(keyPrefix)})([^\\s@]*)$`)

/** Asks the backend for the token's suggestions (it streams git ls-files per query); stale replies are dropped. */
function useSuggestions(key: string, repos: string[], keyPrefix: string) {
    const [items, setItems] = useState<core.Suggestion[]>([])
    const seq = useRef(0)
    const query = (t: {kind: string; q: string} | null) => {
        const n = ++seq.current
        const isKey = !!keyPrefix && t?.kind === keyPrefix
        if (!t || (!key && !repos.length && !isKey)) { setItems([]); return }
        if (isKey) { // from the Cmd+K palette's cache: no backend call per keystroke
            const q = t.q.toLowerCase()
            load(false).then(raw => {
                if (n !== seq.current) return
                const hits = raw.tasks.filter(k => k.key.slice(keyPrefix.length).toLowerCase().includes(q) || k.title.toLowerCase().includes(q)).slice(0, 8)
                setItems(hits.map(k => core.Suggestion.createFrom({insert: k.key, label: k.key, hint: k.title})))
            }, () => {})
            return
        }
        Complete(key, repos, t.kind, t.q).then(r => { if (n === seq.current) setItems(r ?? []) }, () => {})
    }
    return [items, query] as const
}

/**
 * GitHub-style comment box: Write/Preview + toolbar header, textarea, hint/submit footer.
 * Cmd+Enter calls onSubmit; pasted or dropped images are saved via SaveAttachment
 * (attachKey = task key, empty = shared folder) and inserted as markdown.
 */
export function MarkdownEditor({value, onChange, onSubmit, submitLabel = 'Send', submitting, canSubmit = true, attachKey = '', repos = NONE, placeholder, minRows = 3}: {
    value: string; onChange: (v: string) => void; onSubmit?: () => void; submitLabel?: string; submitting?: boolean
    canSubmit?: boolean; attachKey?: string; repos?: string[]; placeholder?: string; minRows?: number
}) {
    const ref = useRef<HTMLTextAreaElement>(null)
    const cur = useRef(value)
    cur.current = value
    const [tab, setTab] = useState('write')
    const [focus, setFocus] = useState(false)
    const [over, setOver] = useState(false)
    const [pending, setPending] = useState(0)
    const submit = pending ? undefined : onSubmit
    // @file / slash-command autocomplete: files and commands of attachKey's task, else of repos.
    const keyPrefix = useKeyPrefix()
    const [found, query] = useSuggestions(attachKey, repos, keyPrefix)
    const [trig, setTrigState] = useState<{kind: string; q: string; at: number} | null>(null)
    const setTrig = (t: typeof trig) => { setTrigState(t); query(t) }
    const [hi, setHi] = useState(0)
    const items = trig ? found : []
    const track = (t: HTMLTextAreaElement) => {
        const m = t.selectionStart === t.selectionEnd ? trigger(keyPrefix).exec(t.value.slice(0, t.selectionStart)) : null
        const next = m ? {kind: m[2], q: m[3], at: t.selectionStart - m[3].length - m[2].length} : null
        if (next?.kind !== trig?.kind || next?.q !== trig?.q || next?.at !== trig?.at) setTrig(next)
        setHi(0)
    }
    const pick = (i: core.Suggestion) => {
        if (!trig) return
        const t = ref.current
        const end = trig.at + trig.kind.length + trig.q.length
        apply(v => ({value: v.slice(0, trig.at) + i.insert + ' ' + v.slice(end), start: trig.at + i.insert.length + 1, end: trig.at + i.insert.length + 1}))
        setTrig(null)
        t?.focus()
    }
    const place = (save: () => Promise<string>) => {
        setPending(n => n + 1)
        const tok = `![Uploading…](#${++uploads})`
        const t = ref.current
        const at = t ? t.selectionStart : cur.current.length
        onChange(cur.current.slice(0, at) + tok + cur.current.slice(at))
        const done = (s: string) => onChange(cur.current.replace(tok, s))
        save().then(p => done(`![image](${p})`), e => { done(''); ShowError(String(e)) })
            .finally(() => setPending(n => n - 1))
    }
    const upload = (files: File[]) => files.filter(f => f.type.startsWith('image/')).forEach(f =>
        place(() => toBase64(f).then(b => SaveAttachment(attachKey, f.name || 'image.' + f.type.split('/')[1].split('+')[0], b))))
    const onPaste = (e: React.ClipboardEvent) => {
        // Finder-copied files may appear only in .files (no usable item), so fall back to it.
        let files = [...e.clipboardData.items].filter(i => i.type.startsWith('image/')).flatMap(i => i.getAsFile() ?? [])
        if (!files.length) files = [...e.clipboardData.files]
        if (files.length) { e.preventDefault(); upload(files); return }
        // WebKit reports an image-only clipboard as "Files" but hands the paste event no data; read it natively.
        if (e.clipboardData.types.includes('Files')) { e.preventDefault(); place(() => SaveClipboardImage(attachKey)) }
    }
    const onDrop = (e: React.DragEvent) => {
        setOver(false)
        if (!e.dataTransfer.files.length) return
        e.preventDefault()
        upload([...e.dataTransfer.files])
    }
    const apply = (fn: (v: string, s: number, e: number) => Edit) => {
        const t = ref.current
        if (!t) return
        const r = fn(t.value, t.selectionStart, t.selectionEnd)
        onChange(r.value)
        requestAnimationFrame(() => { t.focus(); t.setSelectionRange(r.start, r.end) })
    }
    const wrap = (l: string, r = l) => () => apply((v, s, e) => ({
        value: v.slice(0, s) + l + v.slice(s, e) + r + v.slice(e), start: s + l.length, end: e + l.length,
    }))
    const prefix = (p: string) => () => apply((v, s, e) => {
        const from = v.lastIndexOf('\n', s - 1) + 1
        const block = v.slice(from, e).split('\n').map(x => p + x).join('\n')
        return {value: v.slice(0, from) + block + v.slice(e), start: s + p.length, end: from + block.length}
    })
    const link = () => apply((v, s, e) => {
        const text = v.slice(s, e) || 'text'
        const u = s + text.length + 3
        return {value: v.slice(0, s) + '[' + text + '](url)' + v.slice(e), start: u, end: u + 3}
    })
    const onKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
        const mod = e.metaKey || e.ctrlKey
        if (items.length && !mod && ['ArrowDown', 'ArrowUp', 'Enter', 'Tab', 'Escape'].includes(e.key)) {
            e.preventDefault()
            if (e.key === 'ArrowDown') setHi(h => (h + 1) % items.length)
            else if (e.key === 'ArrowUp') setHi(h => (h + items.length - 1) % items.length)
            else if (e.key === 'Escape') setTrig(null)
            else pick(items[hi] ?? items[0])
        }
        else if (mod && e.key === 'Enter') { e.preventDefault(); submit?.() }
        else if (mod && e.key === 'b') { e.preventDefault(); wrap('**')() }
        else if (mod && e.key === 'i') { e.preventDefault(); wrap('_')() }
        else if (e.key === 'Tab' && !e.shiftKey && !mod) {
            const t = e.currentTarget
            const line = t.value.slice(t.value.lastIndexOf('\n', t.selectionStart - 1) + 1, t.selectionStart)
            if (!LIST_LINE.test(line)) return // not in a list: normal focus movement
            e.preventDefault()
            apply((v, s, en) => ({value: v.slice(0, s) + '  ' + v.slice(en), start: s + 2, end: s + 2}))
        }
    }
    const tools: [string, React.ReactNode, () => void][] = [
        ['Bold (⌘B)', <IconBold size={14}/>, wrap('**')], ['Italic (⌘I)', <IconItalic size={14}/>, wrap('_')],
        ['Code', <IconCode size={14}/>, wrap('`')], ['Link', <IconLink size={14}/>, link],
        ['Bulleted list', <IconList size={14}/>, prefix('- ')], ['Task list', <IconListCheck size={14}/>, prefix('- [ ] ')],
    ]
    return (
        <Box
            onFocus={() => setFocus(true)} onBlur={() => setFocus(false)}
            onDragOver={e => { if (tab === 'write' && e.dataTransfer.types.includes('Files')) { e.preventDefault(); setOver(true) } }}
            onDragLeave={e => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setOver(false) }}
            onDrop={tab === 'write' ? onDrop : undefined}
            style={{
                border: '1px solid ' + (over || focus ? 'var(--mantine-primary-color-filled)' : 'var(--mantine-color-default-border)'),
                borderRadius: 'var(--mantine-radius-md)', overflow: 'hidden', width: '100%',
                boxShadow: focus ? '0 0 0 2px var(--mantine-primary-color-light)' : undefined,
                background: over ? 'var(--mantine-primary-color-light)' : undefined,
            }}>
            <Group justify="between" wrap={false} style={{paddingInline: 'var(--mantine-spacing-xs)', paddingBlock: 6, background: 'var(--mantine-color-default-hover)', borderBottom: '1px solid var(--mantine-color-default-border)'}}>
                <SegmentedControl size="xs" value={tab} onChange={setTab} data={[{value: 'write', label: 'Write'}, {value: 'preview', label: 'Preview'}]}/>
                {tab === 'write' && (
                    <Group gap={2} wrap={false}>
                        {tools.map(([label, icon, fn]) => (
                            <Tooltip key={label} label={label}>
                                <ActionIcon variant="subtle" color="gray" size="sm" aria-label={label} onMouseDown={e => e.preventDefault()} onClick={fn}>{icon}</ActionIcon>
                            </Tooltip>
                        ))}
                    </Group>
                )}
            </Group>
            {tab === 'write'
                ? <Popover opened={items.length > 0} position="bottom-start" width="target" offset={0} withinPortal>
                    <Popover.Target>
                        <div>
                            <Textarea ref={ref} variant="unstyled" px="sm" py={4} autosize minRows={minRows} maxRows={14} value={value} placeholder={placeholder}
                                      onChange={e => { onChange(e.target.value); track(e.target) }} onKeyDown={onKeyDown} onPaste={onPaste}
                                      onClick={e => track(e.currentTarget)} onBlur={() => setTrig(null)}/>
                        </div>
                    </Popover.Target>
                    <Popover.Dropdown p={4}>
                        {items.map((i, n) => (
                            <Group key={i.insert} gap="xs" wrap={false} onMouseEnter={() => setHi(n)} onMouseDown={e => { e.preventDefault(); pick(i) }} style={{paddingInline: 'var(--mantine-spacing-xs)', paddingBlock: 2, background: n === hi ? 'var(--mantine-color-default-hover)' : undefined, cursor: 'pointer', borderRadius: 4}}>
                                <Text size="sm" mono tone={trig?.kind === '/' ? 'accent' : 'info'} truncate={trig?.kind === '@' ? 'start' : 'end'} style={{flex: 'none', maxWidth: '100%'}}><span dir="ltr">{i.label}</span></Text>
                                {i.hint && <Text size="xs" tone="muted" truncate>{i.hint}</Text>}
                            </Group>
                        ))}
                    </Popover.Dropdown>
                </Popover>
                : <Stack style={{minHeight: minRows * 24, padding: 'var(--mantine-spacing-sm)'}}>
                    {value.trim() ? <Markdown>{value}</Markdown> : <Text size="sm" tone="muted">Nothing to preview</Text>}
                </Stack>}
            <Group justify="between" wrap={false} style={{paddingInline: 'var(--mantine-spacing-xs)', paddingBlock: 6, borderTop: '1px solid var(--mantine-color-default-border)'}}>
                <Text size="xs" tone="muted">{pending ? 'Uploading…' : <>Markdown supported · @ files · / commands ·{keyPrefix && ` ${keyPrefix} tasks ·`} paste or drop images{onSubmit && ' · ⌘↵ to send'}</>}</Text>
                {onSubmit && <Button size="sm" compact onClick={submit} loading={submitting} disabled={!canSubmit || pending > 0}>{submitLabel}</Button>}
            </Group>
        </Box>
    )
}
