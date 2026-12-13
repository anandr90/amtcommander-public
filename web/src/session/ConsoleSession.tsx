import { useEffect, useRef, useState, type FormEvent, type MouseEvent, type ReactNode } from 'react'
import { ArrowRight, Cable, ChevronDown, Expand, Keyboard, Minimize, Monitor, Plug, Radio, Shield, ShieldCheck, Unplug } from 'lucide-react'
import type { Machine } from '../api'
import { HardwareArt } from '../HardwareArt'
import { ConsoleTelemetry } from './ConsoleTelemetry'
import { desktopViewer, serialViewer, type ConsoleViewer } from './viewers'
import './session.css'

interface ConsoleSessionProps {
  machine: Machine
  machineId: string
  machineName: string
  managementAddress: string
  mode: 'desktop' | 'serial'
  available: boolean
  unavailableReason?: string
  unavailableAction?: ReactNode
  stale?: boolean
  onReviewDetails: () => void
}

type State = 'offline' | 'connecting' | 'consent' | 'viewing' | 'controlling'

interface Startup {
  id: string
  state: 'consent_required' | 'ticket'
  ticket?: string
  expiresAt: string
  simulated: boolean
}

interface Connection {
  id?: string
  socket?: WebSocket
  renewal?: ReturnType<typeof setInterval>
  viewer?: ConsoleViewer
  token?: Uint8Array
  wantsControl: boolean
}

const encoder = new TextEncoder()
const maxInput = 1024
const maxBuffered = 8192

async function sessionRequest(path: string, method: string, body?: object): Promise<Response> {
  return fetch(path, {
    method,
    headers: body ? { 'Content-Type': 'application/json' } : undefined,
    body: body ? JSON.stringify(body) : undefined,
    credentials: 'same-origin',
    cache: 'no-store',
  })
}

function leave(id: string): void {
  void fetch(`/api/sessions/${encodeURIComponent(id)}`, {
    method: 'DELETE', credentials: 'same-origin', cache: 'no-store', keepalive: true,
  }).catch(() => {})
}

async function message(response: Response, fallback: string): Promise<string> {
  const payload = await response.json().catch(() => null)
  return typeof payload?.error === 'string' ? payload.error : fallback
}

export function ConsoleSession({
  machine, machineId, machineName, managementAddress, mode, available, unavailableReason, unavailableAction, stale, onReviewDetails,
}: ConsoleSessionProps) {
  const [state, setState] = useState<State>('offline')
  const [error, setError] = useState('')
  const [code, setCode] = useState('')
  const [consentExpiry, setConsentExpiry] = useState(0)
  const [remaining, setRemaining] = useState(0)
  const [checkingCode, setCheckingCode] = useState(false)
  const [simulated, setSimulated] = useState(false)
  const [capturing, setCapturing] = useState(false)
  const surface = useRef<HTMLElement>(null)
  const [expanded, setExpanded] = useState(false)
  const [toolsOpen, setToolsOpen] = useState(false)
  const canvas = useRef<HTMLCanvasElement>(null)
  const terminal = useRef<HTMLDivElement>(null)
  const connection = useRef<Connection>()
  const desktop = mode === 'desktop'
  const title = desktop ? 'Desktop' : 'Serial'
  const ConsoleIcon = desktop ? Monitor : Cable

  function disconnect(reason = '', updateView = true) {
    const run = connection.current
    connection.current = undefined
    if (run) {
      run.token = undefined
      run.wantsControl = false
      clearInterval(run.renewal)
      run.viewer?.dispose()
      run.socket?.close()
      if (run.id) leave(run.id)
    }
    if (updateView) {
      setToolsOpen(false)
      setState('offline')
      setCapturing(false)
      setConsentExpiry(0)
      setCheckingCode(false)
      setCode('')
      setError(reason)
    }
  }

  function release() {
    const run = connection.current
    if (!run || (!run.token && !run.wantsControl)) return
    run.wantsControl = false
    run.token = undefined
    run.viewer?.resetInput()
    if (run.socket?.readyState === WebSocket.OPEN) {
      run.socket.send(JSON.stringify({ type: 'release' }))
    }
    setCapturing(false)
    setState('viewing')
  }

  async function enterFullscreen() {
    const element = surface.current
    if (!element) return
    setToolsOpen(false)
    if (document.fullscreenEnabled && element.requestFullscreen) {
      try {
        await element.requestFullscreen({ navigationUI: 'hide' })
        setExpanded(document.fullscreenElement === element)
        return
      } catch {
        // Embedded and mobile browsers can expose the API but deny the request.
      }
    }
    if (element.isConnected) setExpanded(true)
  }

  function exitFullscreen() {
    if (surface.current && document.fullscreenElement === surface.current) {
      void document.exitFullscreen().catch(() => {
        if (!document.fullscreenElement) setExpanded(false)
      })
    } else {
      setExpanded(false)
    }
  }

  useEffect(() => {
    const element = surface.current
    const sync = () => setExpanded(document.fullscreenElement === element)
    document.addEventListener('fullscreenchange', sync)
    return () => document.removeEventListener('fullscreenchange', sync)
  }, [])

  useEffect(() => {
    const escape = (event: KeyboardEvent) => {
      if (!surface.current || (!expanded && document.fullscreenElement !== surface.current)) return
      if (event.key !== 'Escape' || event.shiftKey || document.querySelector('dialog[open]')) return
      // Consume the local exit key before the canvas or terminal can forward it.
      event.preventDefault()
      event.stopPropagation()
      exitFullscreen()
    }
    window.addEventListener('keydown', escape, true)
    return () => window.removeEventListener('keydown', escape, true)
  }, [expanded])

  useEffect(() => {
    const visibility = () => { if (document.hidden) release() }
    const hide = () => disconnect('', false)
    window.addEventListener('blur', release)
    window.addEventListener('pagehide', hide)
    document.addEventListener('visibilitychange', visibility)
    return () => {
      window.removeEventListener('blur', release)
      window.removeEventListener('pagehide', hide)
      document.removeEventListener('visibilitychange', visibility)
      disconnect('', false)
    }
  }, [machineId, mode])

  useEffect(() => {
    if (!available && connection.current) disconnect(unavailableReason ?? 'This console is unavailable.')
  }, [available, unavailableReason])

  useEffect(() => {
    if (!consentExpiry) return
    const tick = () => {
      const seconds = Math.ceil((consentExpiry - Date.now()) / 1000)
      setRemaining(Math.max(0, seconds))
      if (seconds <= 0 && connection.current) disconnect('The consent request expired. Connect again to request a new code.')
    }
    tick()
    const interval = setInterval(tick, 1000)
    return () => clearInterval(interval)
  }, [consentExpiry])

  function openSocket(run: Connection, ticket: string) {
    const url = new URL(`/api/sessions/${encodeURIComponent(run.id ?? '')}/stream`, window.location.origin)
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:'
    const socket = new WebSocket(url, ['amt-console-v1', ticket])
    run.socket = socket
    socket.binaryType = 'arraybuffer'
    socket.onclose = (event) => {
      if (connection.current === run) disconnect(event.reason || 'The console disconnected. Connect again to view the machine.')
    }
    socket.onerror = () => {
      if (connection.current === run) disconnect('The console connection could not be opened.')
    }
    const sendBinary = (data: Uint8Array, token?: Uint8Array) => {
      if (socket.readyState !== WebSocket.OPEN || connection.current !== run) return
      if (socket.bufferedAmount > maxBuffered) {
        disconnect('The console connection stalled. Connect again to continue.')
        return
      }
      const header = token ? 1 + token.length : 1
      const packet = new Uint8Array(header + data.length)
      if (token) {
        packet[0] = 1
        packet.set(token, 1)
      }
      packet.set(data, header)
      socket.send(packet)
    }
    const canControl = () => Boolean(run.token && connection.current === run && document.hasFocus() && !document.hidden)
    const callbacks = {
      displayCommand: (data: Uint8Array) => sendBinary(data),
      input(data: Uint8Array) {
        if (!canControl()) return
        if (data.length > maxInput) {
          setError('Paste up to 1024 bytes at a time.')
          return
        }
        sendBinary(data, run.token)
      },
      controlling: canControl,
      release,
      ready() { if (connection.current === run) setState('viewing') },
    }

    socket.onmessage = (event) => {
      if (connection.current !== run) return
      try {
        if (typeof event.data !== 'string') {
          if (event.data instanceof ArrayBuffer) run.viewer?.receive(new Uint8Array(event.data))
          return
        }
        const notice = JSON.parse(event.data)
        if (notice.type === 'ready') {
          if (desktop && canvas.current) run.viewer = desktopViewer(canvas.current, callbacks)
          else if (!desktop && terminal.current) run.viewer = serialViewer(terminal.current, callbacks)
          else throw new Error('The console viewer could not be mounted.')
          let renewing = false
          run.renewal = setInterval(async () => {
            if (renewing || connection.current !== run) return
            renewing = true
            try {
              const response = await sessionRequest(`/api/sessions/${encodeURIComponent(run.id ?? '')}/renew`, 'POST', {})
              if (!response.ok && connection.current === run) disconnect('The console authorization ended. Connect again.')
            } catch {
              if (connection.current === run) disconnect('Console authorization could not be renewed.')
            } finally {
              renewing = false
            }
          }, 12_000)
        } else if (notice.type === 'control') {
          if (run.wantsControl && document.hasFocus() && !document.hidden && typeof notice.token === 'string' && /^[a-f0-9]{32}$/.test(notice.token)) {
            run.token = encoder.encode(notice.token)
            setCapturing(false)
            setState('controlling')
          } else {
            release()
          }
        } else if (notice.type === 'control_error') {
          release()
          setError(notice.error || 'Could not take control of the console.')
        }
      } catch {
        disconnect('The viewer could not read the console stream.')
      }
    }
  }

  function consume(result: Startup, run: Connection) {
    if (connection.current !== run) {
      leave(result.id)
      return
    }
    run.id = result.id
    setSimulated(result.simulated)
    if (result.state === 'consent_required') {
      const expiry = Date.parse(result.expiresAt)
      setConsentExpiry(expiry)
      setRemaining(Math.max(0, Math.ceil((expiry - Date.now()) / 1000)))
      setState('consent')
    } else if (result.ticket) {
      setConsentExpiry(0)
      setState('connecting')
      openSocket(run, result.ticket)
    } else {
      disconnect('The server did not issue a console ticket.')
    }
  }

  async function connect() {
    if (!available || connection.current) return
    const run: Connection = { wantsControl: false }
    connection.current = run
    setError('')
    setState('connecting')
    try {
      const response = await sessionRequest(`/api/machines/${encodeURIComponent(machineId)}/sessions`, 'POST', { mode })
      if (response.ok) consume(await response.json(), run)
      else {
        const reason = await message(response, 'Could not start the console session.')
        if (connection.current === run) disconnect(reason)
      }
    } catch {
      if (connection.current === run) disconnect('The console request could not be completed.')
    }
  }

  async function consent(event: FormEvent) {
    event.preventDefault()
    const run = connection.current
    if (!run?.id || !/^[0-9]{6}$/.test(code) || checkingCode) return
    setCheckingCode(true)
    setError('')
    setCode('')
    try {
      const response = await sessionRequest(`/api/sessions/${encodeURIComponent(run.id)}/consent`, 'POST', { code })
      if (response.ok) consume(await response.json(), run)
      else {
        const reason = await message(response, 'The consent code could not be verified.')
        if (connection.current === run) {
          if (response.status === 422) setError(reason)
          else disconnect(reason)
        }
      }
    } catch {
      if (connection.current === run) disconnect('The consent confirmation could not be completed.')
    } finally {
      if (connection.current === run) setCheckingCode(false)
    }
  }

  function capture() {
    const run = connection.current
    if (!run?.viewer || run.socket?.readyState !== WebSocket.OPEN) return
    if (run.wantsControl || run.token) {
      release()
      return
    }
    run.viewer.focus()
    if (!document.hasFocus() || document.hidden) return
    setError('')
    setCapturing(true)
    setToolsOpen(false)
    run.wantsControl = true
    run.socket.send(JSON.stringify({ type: 'capture' }))
  }

  const online = state === 'viewing' || state === 'controlling'
  const showUnavailableAction = !available && unavailableAction
  const verificationCurrent = !stale && machine.status === 'verified' && machine.lastResult === 'success' && machine.capabilitiesCurrent !== false
  const listener = verificationCurrent ? machine.capabilities?.listenerStatus : undefined
  const setting = verificationCurrent && desktop ? machine.capabilities?.desktopStatus : undefined
  const verification = verificationCurrent ? 'Verified' : machine.status === 'pending' ? 'Pending' : 'Unverified'
  const listenerLabel = listener === 'enabled' ? 'Enabled' : listener === 'disabled' ? 'Disabled' : 'Unverified'
  const consoleName = desktop ? 'Remote Desktop' : 'Serial-over-LAN'
  const disabledKvm = showUnavailableAction && setting === 'disabled'
  const offlineTitle = showUnavailableAction
    ? disabledKvm ? 'KVM is disabled' : 'Redirection listener is disabled'
    : error ? 'Console disconnected'
      : available ? 'Ready to connect' : `${title} console unavailable`
  const offlineMessage = disabledKvm && machine.power === 'on'
    ? `Enable KVM on ${machineName} to open a desktop session.`
    : showUnavailableAction || !error
      ? available ? 'Sessions start in view-only mode.' : unavailableReason || 'This console is unavailable.'
      : error
  const status = {
    offline: 'Disconnected',
    connecting: 'Connecting…',
    consent: 'On-site consent required',
    viewing: 'View only',
    controlling: 'Control active',
  }[state]

  function holdFocus(event: MouseEvent<HTMLButtonElement>) {
    if (connection.current?.wantsControl) event.preventDefault()
  }

  const sendKeys = desktop && state === 'controlling' && (
    <button className="button button-quiet" type="button" onMouseDown={holdFocus}
      onClick={() => connection.current?.viewer?.specialKeys?.()}>Send Ctrl + Alt + Del</button>
  )
  const expandLabel = expanded ? 'Exit fullscreen' : 'Enter fullscreen'
  const expand = (
    <button className="button button-quiet console-session-expand" type="button" onMouseDown={holdFocus} onClick={expanded ? exitFullscreen : enterFullscreen}
      aria-label={expandLabel} title={expandLabel}>
      {expanded ? <Minimize size={16} aria-hidden /> : <Expand size={16} aria-hidden />}
    </button>
  )

  return (
    <section ref={surface} className={`console-session${expanded ? ' console-session-expanded' : ''}`} aria-label={`${title} console for ${machineName}`}>
      <div className="console-session-frame">
        {state !== 'offline' && (
          <header className="console-session-toolbar" data-open={toolsOpen || undefined}>
            {expanded && online && (
              <button className="console-tools-handle" type="button" aria-expanded={toolsOpen}
                title={status + ' · Console controls'} data-controlling={state === 'controlling' || undefined}
                aria-label={toolsOpen ? 'Hide console controls' : 'Show console controls'}
                onMouseDown={holdFocus} onClick={() => setToolsOpen(value => !value)}>
                <ChevronDown size={16} aria-hidden />
              </button>
            )}
            <div className="console-session-heading">
              <ConsoleIcon size={18} aria-hidden />
              <div>
                <h2>{consoleName}</h2>
                <span title={managementAddress}>{machineName} <span aria-hidden>·</span> {managementAddress}</span>
              </div>
            </div>
            <div className="console-session-actions">
              {expanded && online && <span role="status">{status}{state === 'controlling' && ' · Shift + Esc to release'}</span>}
              {expanded && sendKeys}
              {online && <button className="button button-quiet" type="button" disabled={capturing} onMouseDown={holdFocus} onClick={capture}>
                <Keyboard size={16} aria-hidden /> {state === 'controlling' ? 'Release control' : capturing ? 'Taking control…' : 'Take control'}
              </button>}
              <button className="button button-quiet" type="button" onClick={() => disconnect()}>
                <Unplug size={16} aria-hidden /> Disconnect
              </button>
              {expand}
            </div>
          </header>
        )}
        <div className={`console-session-screen ${online ? 'is-online' : state === 'offline' ? 'is-offline' : 'is-waiting'}`}>
          {desktop ? <canvas className="console-session-desktop" ref={canvas} tabIndex={online ? 0 : -1} aria-label="Remote desktop screen" onBlur={release} /> :
            <div className="console-session-terminal" ref={terminal} onBlur={(event) => {
              if (!event.currentTarget.contains(event.relatedTarget)) release()
            }} />}
          {state === 'offline' && (
            <div className="console-offline">
              <div className="console-offline-expand">{expand}</div>
              <div className="console-art" aria-hidden="true"><HardwareArt variant="console" /></div>
              <div className="console-offline-copy">
                <p className="console-mode-label"><ConsoleIcon size={15} aria-hidden /> {consoleName}</p>
                <h2>{offlineTitle}</h2>
                <p className="console-offline-description">{offlineMessage}</p>
                <div className="console-offline-actions">
                  {showUnavailableAction ? unavailableAction : (
                    <button className="button button-primary" type="button" onClick={connect} disabled={!available}>
                      {error ? 'Connect again' : 'Connect'} <ArrowRight size={20} aria-hidden />
                    </button>
                  )}
                  <button className="console-details-link" type="button" onClick={onReviewDetails}>Machine details</button>
                </div>
              </div>
            </div>
          )}
          {state === 'connecting' && <div className="console-session-overlay"><p>Opening {title.toLowerCase()} for {machineName}…</p></div>}
          {state === 'consent' && (
            <form className="console-session-overlay console-session-consent" onSubmit={consent}>
              <Keyboard className="console-session-mode-icon" size={29} strokeWidth={1.4} aria-hidden />
              <h2>Enter the code shown on site</h2>
              <p>Ask the person at {machineName} for the code on its screen. It expires in {Math.floor(remaining / 60)}:{String(remaining % 60).padStart(2, '0')}.</p>
              <label htmlFor="console-consent-code">Six-digit consent code</label>
              <input id="console-consent-code" value={code} onChange={(event) => setCode(event.target.value.replace(/[^0-9]/g, '').slice(0, 6))} inputMode="numeric" autoComplete="off" maxLength={6} />
              {error && <p role="alert">{error}</p>}
              <button className="button button-primary" type="submit" disabled={code.length !== 6 || checkingCode}>{checkingCode ? 'Checking…' : 'Confirm consent'}</button>
            </form>
          )}
        </div>
        {expanded && online && error && <p className="console-fullscreen-alert" role="alert">{error}</p>}
        <dl className="console-status-rail">
          <div>
            <dt>Verification</dt>
            <dd className={verificationCurrent ? 'is-good' : 'is-attention'}>
              {verificationCurrent ? <ShieldCheck aria-hidden /> : <Shield aria-hidden />}{verification}
            </dd>
          </div>
          <div>
            <dt>Listener</dt>
            <dd className={listener === 'enabled' ? 'is-good' : undefined}><Radio aria-hidden />{listenerLabel}</dd>
          </div>
          <div>
            <dt>Session</dt>
            <dd role="status" className={state === 'controlling' ? 'is-good' : online ? 'is-active' : undefined}>
              {state === 'offline' ? <Unplug aria-hidden /> : <Plug aria-hidden />}{status}
            </dd>
          </div>
        </dl>
        {online && !expanded && <footer className="console-session-footer">
          {simulated && <span>Simulated console</span>}
          {state === 'controlling' && <span><kbd>Shift + Esc</kbd> releases control</span>}
          {error && <span role="alert">{error}</span>}
          {sendKeys}
        </footer>}
      </div>
      <ConsoleTelemetry machineId={machineId} hidden={expanded} />
    </section>
  )
}
