// Serves the Vue SPA from Cloudflare's edge and forwards /api/* requests
// to whichever backend host is connected to the Cloudflare Tunnel.

export default {
  async fetch(request, env) {
    const url = new URL(request.url)

    if (!url.pathname.startsWith('/api/')) {
      return env.ASSETS.fetch(request)
    }

    if (!env.API_ORIGIN) {
      return Response.json(
        { error: 'backend origin is not configured' },
        { status: 503 },
      )
    }

    const upstream = new URL(url.pathname + url.search, env.API_ORIGIN)
    const headers = new Headers(request.headers)
    headers.delete('host')

    const init = {
      method: request.method,
      headers,
      redirect: 'manual',
    }
    if (request.method !== 'GET' && request.method !== 'HEAD') {
      init.body = request.body
    }

    return fetch(upstream.toString(), init)
  },
}
