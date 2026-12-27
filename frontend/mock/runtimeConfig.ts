// Where no gateway serves the page: ?modules=a,b (empty: none, else every compiled-in one), ?stale (a build
// older than the mock's /build-id), ?theme=<id> (this device's theme). Classic inline: it runs before the app.
export function runtimeConfigScript(compiled: string[]): string {
  return `(function () {
  var q = new URLSearchParams(location.search)
  var theme = q.get('theme')
  if (theme) try { localStorage.setItem('poseidon.theme', theme) } catch (e) {}
  var m = q.get('modules')
  var modules = m === null ? ${JSON.stringify(compiled)} : m.split(',').filter(Boolean)
  var el = document.getElementById('poseidon-runtime-config')
  if (!el) {
    el = document.createElement('script')
    el.id = 'poseidon-runtime-config'
    el.type = 'application/json'
    document.head.appendChild(el)
  }
  var stale = q.has('stale')
  el.textContent = JSON.stringify(stale ? { modules: modules, buildId: 'stale' } : { modules: modules })
  // Repeats because the app attaches its listener only after mounting, which a remote load delays.
  if (stale) setInterval(function () { document.dispatchEvent(new Event('visibilitychange')) }, 2000)
})()`
}

// The ids the gateway at base runs, read from its /api/modules with the page's cookie; undefined
// when it does not answer, as before a sign-in with OIDC on.
export async function gatewayModules(base: string, cookie?: string): Promise<string[] | undefined> {
  try {
    const res = await fetch(new URL('/api/modules', base), {
      headers: cookie ? { cookie } : {},
      signal: AbortSignal.timeout(3000),
    })
    if (!res.ok) return undefined
    const modules = (await res.json()) as { id: string; enabled: boolean }[]
    return modules.filter((m) => m.enabled).map((m) => m.id)
  } catch {
    return undefined
  }
}
