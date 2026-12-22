import { createHash } from 'node:crypto'
import { defineConfig, type Plugin } from 'vite'
import react from '@vitejs/plugin-react'

// Adds Subresource Integrity (sha384) to the script and stylesheet tags of the built
// index.html, so the browser refuses an asset that was altered after the build.
function subresourceIntegrity(): Plugin {
  return {
    name: 'subresource-integrity',
    apply: 'build',
    enforce: 'post',
    transformIndexHtml: {
      order: 'post',
      handler(html, ctx) {
        return html.replace(/<(script|link)\b([^>]*?)\b(src|href)="\/([^"]+)"([^>]*)>/g, (tag, name, pre, attr, file, post) => {
          const out = ctx.bundle?.[file]
          if (!out) return tag
          const source = out.type === 'chunk' ? out.code : out.source
          const digest = createHash('sha384').update(source).digest('base64')
          return `<${name}${pre}${attr}="/${file}"${post} integrity="sha384-${digest}">`
        })
      },
    },
  }
}

// `npm run dev` against the local stack (docker compose): the management API is
// proxied to Envoy, as nginx does in the container, and /config.json comes from
// PORTAL_OIDC_* variables, defaulting to the fake IdP.
const api = process.env.PORTAL_API_UPSTREAM ?? 'http://localhost:10000'

export default defineConfig({
  plugins: [
    react(),
    subresourceIntegrity(),
    {
      name: 'portal-dev-config',
      configureServer(server) {
        server.middlewares.use('/config.json', (_req, res) => {
          res.setHeader('Content-Type', 'application/json')
          res.setHeader('Cache-Control', 'no-store')
          res.end(JSON.stringify({
            authority: process.env.PORTAL_OIDC_AUTHORITY ?? 'http://localhost:9000',
            client_id: process.env.PORTAL_OIDC_CLIENT_ID ?? 'gateway-portal',
            scope: process.env.PORTAL_OIDC_SCOPE ?? 'openid profile offline_access Gateway.Access',
          }))
        })
      },
    },
  ],
  server: {
    port: 5173,
    strictPort: true,
    proxy: {
      '/v1/me': { target: api, changeOrigin: true },
      '/v1/api-keys': { target: api, changeOrigin: true },
      '/v1/admin/': { target: api, changeOrigin: true },
    },
  },
  build: {
    target: 'es2022',
    sourcemap: false,
    // Everything is a file under /assets: no data: URIs (CSP img-src/font-src 'self')
    // and no inline module preload polyfill (CSP script-src 'self').
    assetsInlineLimit: 0,
    modulePreload: { polyfill: false },
  },
})
