import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter } from 'react-router'
import { App } from './App'
import { AuthProvider, errorText } from './auth'
import { loadConfig } from './config'
import './styles.css'

const root = createRoot(document.getElementById('root')!)

loadConfig().then(
  (config) =>
    root.render(
      <StrictMode>
        <BrowserRouter>
          <AuthProvider config={config}>
            <App />
          </AuthProvider>
        </BrowserRouter>
      </StrictMode>,
    ),
  (e: unknown) =>
    root.render(
      <main className="splash">
        <h1>LLM gateway portal</h1>
        <p role="alert" className="error">
          The portal is not configured correctly: {errorText(e)}
        </p>
      </main>,
    ),
)
