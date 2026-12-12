// Stand-in for the Wails bridge when the UI is served by `conveyor serve` to a plain browser (no window.go):
// bindings become POST /rpc/<Method>, events come from GET /events (internal/serve). Under Wails this file does nothing.
const w = window as any
if (!w.go) {
    const subs = new Map<string, Set<(...a: any[]) => void>>()
    const fire = (name: string, data: any[] = []) => subs.get(name)?.forEach(f => f(...data))
    const es = new EventSource('/events')
    let opened = false
    // EventSource reconnects by itself; whatever changed while it was away is picked up by a refetch.
    es.onopen = () => { if (opened) fire('db:changed'); opened = true }
    // A refused reconnect (serve restarted, so the session is gone) closes the stream for good: back to the login page.
    es.onerror = () => { if (es.readyState === EventSource.CLOSED) location.reload() }
    es.onmessage = m => {
        const {name, data} = JSON.parse(m.data)
        if (name === 'session:taken') {
            es.close()
            alert('Another client took over this Conveyor session.')
            location.reload() // back to the login page
            return
        }
        fire(name, data)
    }
    // Native dialogs live on the server's side of the seam; a browser has its own.
    const local: Record<string, (...a: any[]) => Promise<any>> = {
        ShowError: async (msg: string) => alert(msg),
        Confirm: async (msg: string) => confirm(msg),
    }
    const rpc = (method: string) => async (...args: any[]) => {
        const r = await fetch('/rpc/' + method, {method: 'POST', body: JSON.stringify(args)})
        if (r.status === 401) { location.reload(); return new Promise(() => {}) } // session gone: login page
        if (!r.ok) throw await r.text()
        const j = await r.json()
        if (j.error !== undefined) throw j.error // Wails rejects with the error string too
        return j.result
    }
    w.go = {ui: {App: new Proxy({}, {get: (_, m: string) => local[m] ?? rpc(m)})}}
    w.runtime = {
        EventsOnMultiple: (name: string, cb: (...a: any[]) => void) => {
            if (!subs.has(name)) subs.set(name, new Set())
            subs.get(name)!.add(cb)
            return () => subs.get(name)!.delete(cb)
        },
        BrowserOpenURL: (url: string) => window.open(url, '_blank', 'noopener'),
    }
}
export {}
