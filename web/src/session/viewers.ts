import { AMTDesktop, AMTKeyCodeConverter, DataProcessor, type IKvmDataCommunicator } from '@device-management-toolkit/ui-toolkit/core'
import { Terminal } from '@xterm/xterm'
import '@xterm/xterm/css/xterm.css'

export interface ConsoleViewer {
  receive(data: Uint8Array): void
  focus(): void
  resetInput(): void
  dispose(): void
  specialKeys?(): void
}

interface ViewerCallbacks {
  displayCommand(data: Uint8Array): void
  input(data: Uint8Array): void
  controlling(): boolean
  release(): void
  ready(): void
}

function toBytes(data: string): Uint8Array {
  return Uint8Array.from(data, (char) => char.charCodeAt(0))
}

function toBinary(data: Uint8Array): string {
  let result = ''
  for (let i = 0; i < data.length; i += 8192) {
    result += String.fromCharCode(...data.subarray(i, i + 8192))
  }
  return result
}

export function desktopViewer(canvas: HTMLCanvasElement, callbacks: ViewerCallbacks): ConsoleViewer {
  const context = canvas.getContext('2d')
  if (!context) throw new Error('The browser could not open a desktop canvas.')
  const desktop = new AMTDesktop(context)
  desktop.start()
  desktop.state = 3 // The broker already negotiated RFB through ClientInit.
  // The upstream ZRLE decoder evaluates its fixed Huffman tables at runtime.
  desktop.useZRLE = false
  desktop.frameRateDelay = 50

  const noop = () => {}
  let disposed = false
  const communications: IKvmDataCommunicator = {
    send: (data) => { if (!disposed) callbacks.displayCommand(toBytes(data)) },
    socketSend: noop,
    onProcessData: noop,
    onStart: noop,
    onNewState: noop,
    onStateChanged: noop,
    onError: noop,
    start: noop,
    stop: noop,
    onSendKvmData: noop,
  }
  const processor = new DataProcessor(communications, desktop)
  const keys = new Map<string, number>()
  let receivedInit = false
  let receivedFrame = false

  function sendKey(key: number, down: boolean) {
    const data = Uint8Array.of(4, down ? 1 : 0, 0, 0, 0, 0, 0, 0)
    new DataView(data.buffer).setUint32(4, key)
    callbacks.input(data)
  }

  function keyDown(event: KeyboardEvent) {
    if (!callbacks.controlling()) return
    event.preventDefault()
    if (event.key === 'Escape' && event.shiftKey) {
      callbacks.release()
      return
    }
    if (event.isComposing || event.repeat) return
    const key: unknown = AMTKeyCodeConverter.convertAMTKeyCode(event)
    if (typeof key === 'number') {
      keys.set(event.code, key)
      sendKey(key, true)
    }
  }

  function keyUp(event: KeyboardEvent) {
    if (!callbacks.controlling()) return
    event.preventDefault()
    const key = keys.get(event.code)
    if (key !== undefined) {
      keys.delete(event.code)
      sendKey(key, false)
    }
  }

  function pointer(event: MouseEvent, scroll = 0) {
    if (!callbacks.controlling()) return
    const rect = canvas.getBoundingClientRect()
    const scale = Math.min(rect.width / canvas.width, rect.height / canvas.height)
    if (!scale) return
    event.preventDefault()
    const xOffset = (rect.width - canvas.width * scale) / 2
    const yOffset = (rect.height - canvas.height * scale) / 2
    const x = Math.max(0, Math.min(canvas.width - 1, Math.floor((event.clientX - rect.left - xOffset) / scale)))
    const y = Math.max(0, Math.min(canvas.height - 1, Math.floor((event.clientY - rect.top - yOffset) / scale)))
    const buttons = (event.buttons & 1) | ((event.buttons & 2) << 1) | ((event.buttons & 4) >> 1)
    callbacks.input(Uint8Array.of(5, buttons | scroll, x >> 8, x & 255, y >> 8, y & 255))
    if (scroll) callbacks.input(Uint8Array.of(5, buttons, x >> 8, x & 255, y >> 8, y & 255))
  }

  function pointerDown(event: PointerEvent) {
    if (!callbacks.controlling()) return
    canvas.setPointerCapture(event.pointerId)
    pointer(event)
  }
  const move = (event: PointerEvent) => pointer(event)
  const wheel = (event: WheelEvent) => pointer(event, event.deltaY < 0 ? 8 : 16)
  const contextMenu = (event: MouseEvent) => { if (callbacks.controlling()) event.preventDefault() }
  const events = new AbortController()
  const options = { signal: events.signal }
  canvas.addEventListener('keydown', keyDown, options)
  canvas.addEventListener('keyup', keyUp, options)
  canvas.addEventListener('pointerdown', pointerDown, options)
  canvas.addEventListener('pointermove', move, options)
  canvas.addEventListener('pointerup', move, options)
  canvas.addEventListener('pointercancel', callbacks.release, options)
  canvas.addEventListener('wheel', wheel, { ...options, passive: false })
  canvas.addEventListener('contextmenu', contextMenu, options)
  return {
    receive(data) {
      if (processor.acc.length + data.length > 32 * 1024 * 1024) {
        throw new Error('The desktop frame exceeded the viewer limit.')
      }
      processor.processData(toBinary(data))
      if (receivedInit && !receivedFrame && desktop.state === 4) {
        receivedFrame = true
        callbacks.ready()
      }
      receivedInit = true
    },
    focus: () => canvas.focus(),
    resetInput: () => keys.clear(),
    dispose() {
      disposed = true
      events.abort()
      keys.clear()
      context.clearRect(0, 0, canvas.width, canvas.height)
    },
    specialKeys() {
      for (const key of [0xffe3, 0xffe9, 0xffff]) sendKey(key, true)
      for (const key of [0xffff, 0xffe9, 0xffe3]) sendKey(key, false)
    },
  }
}

export function serialViewer(element: HTMLElement, callbacks: ViewerCallbacks): ConsoleViewer {
  const fontFamily = 'ui-monospace, SFMono-Regular, Consolas, monospace'
  const terminal = new Terminal({
    fontFamily, fontSize: 13, cursorBlink: false,
    scrollback: 1000, convertEol: false,
    theme: { background: '#151311', foreground: '#e8ddce', cursor: '#d4ae68' },
  })
  terminal.open(element)
  const measure = document.createElement('canvas').getContext('2d')
  if (measure) measure.font = `13px ${fontFamily}`
  const cellWidth = measure?.measureText('M').width ?? 8
  // Measure rendered cells so font metrics and browser zoom do not leave unused rows.
  const screen = element.querySelector('.xterm-screen')
  const resize = new ResizeObserver(() => {
    const bounds = screen?.getBoundingClientRect()
    const width = bounds?.width ? bounds.width / terminal.cols : cellWidth
    const height = bounds?.height ? bounds.height / terminal.rows : 17
    terminal.resize(Math.max(12, Math.floor((element.clientWidth - 16) / width)), Math.max(4, Math.floor(element.clientHeight / height)))
  })
  resize.observe(element)
  terminal.attachCustomKeyEventHandler((event) => {
    if (event.type === 'keydown' && callbacks.controlling() && event.key === 'Escape' && event.shiftKey) {
      callbacks.release()
      return false
    }
    return true
  })
  const encoder = new TextEncoder()
  const input = terminal.onData((string) => {
    if (callbacks.controlling()) callbacks.input(encoder.encode(string))
  })
  callbacks.ready()
  return {
    receive: (data) => terminal.write(data),
    focus: () => terminal.focus(),
    resetInput: () => terminal.blur(),
    dispose() {
      input.dispose()
      resize.disconnect()
      terminal.dispose()
    },
  }
}
