import Connection, { ConnectionRuntime, ConnectionTarget } from "./connection";
import { cryptoReady } from "./crypto";
import { controlKeyFromJSON, ControlKey } from "./message";
import { KEY_MAP } from "./gen_js_from_hbb";
import { initZstd } from "./common";
import { managedSession } from "./ljw";
import PCMPlayer from "pcm-player";

export type RemoteEvent = { name: string; [key: string]: unknown };
export type Modifiers = { alt: boolean; ctrl: boolean; shift: boolean; meta: boolean };
export type ManagedRemoteOptions = {
  canvas: HTMLCanvasElement;
  apiBaseURL: URL;
  target: ConnectionTarget;
  launchSession: string;
  muted: boolean;
  disableClipboard: boolean;
  onEvent(event: RemoteEvent): void;
};

export interface ManagedRemote {
  start(): Promise<void>;
  close(): void;
  login(password: string, remember: boolean): void;
  key(name: string, down: boolean, modifiers: Modifiers, code: string): void;
  mouse(mask: number, x: number, y: number, modifiers: Modifiers): void;
  text(value: string): void;
  releaseInput(): void;
  refresh(): void;
  switchDisplay(index: number): void;
  changeResolution(display: number, index: number): void;
  ctrlAltDel(): void;
  lockScreen(): void;
  restart(): void;
  chat(text: string): void;
  setRecording(active: boolean): void;
  setQuality(quality: "low" | "balanced" | "best" | number, fps: number): void;
  setOption(name: "disable-audio" | "disable-clipboard" | "show-remote-cursor" | "lock-after-session-end", enabled: boolean): void;
}

let dependencies: Promise<void> | undefined;

function loadScript(path: string, available: () => boolean) {
  if (available()) return Promise.resolve();
  return new Promise<void>((resolve, reject) => {
    const script = document.createElement("script");
    const timer = window.setTimeout(() => finish(new Error("远程组件加载超时")), 15000);
    const finish = (error?: Error) => {
      window.clearTimeout(timer);
      script.onload = script.onerror = null;
      if (error) { script.remove(); reject(error); }
      else resolve();
    };
    script.src = path;
    script.onload = () => finish(available() ? undefined : new Error("远程组件不可用"));
    script.onerror = () => finish(new Error("远程组件加载失败"));
    document.head.append(script);
  });
}

function ready(webClient: string) {
  dependencies ??= Promise.all([
    cryptoReady,
    initZstd(),
    loadScript(webClient + "/yuv-canvas-1.2.6.js", () => Boolean((window as any).YUVCanvas)),
    loadScript(webClient + "/ogvjs-1.8.6/ogv.js", () => Boolean((window as any).OGVLoader)),
  ]).then(() => {
    (window as any).OGVLoader.base = webClient + "/ogvjs-1.8.6";
  }).catch((error) => { dependencies = undefined; throw error; });
  return dependencies;
}

function createAudioWorker(webClient: string) {
  const src = webClient + "/libopus.js?v=74b70c72";
  if (src.startsWith("/")) return new Worker(src);
  // Classic workers need a local entry point. Opus accepts an explicit WASM URL.
  const code = `self.LIBOPUS_WASM_URL=${JSON.stringify(webClient + "/libopus.wasm")};importScripts(${JSON.stringify(src)});`;
  const url = URL.createObjectURL(new Blob([code], { type: "text/javascript" }));
  try { return new Worker(url); }
  finally { URL.revokeObjectURL(url); }
}

const browserKeys: Record<string, string> = {
  Enter: "VK_RETURN", " ": "VK_SPACE", ArrowLeft: "VK_LEFT", ArrowRight: "VK_RIGHT",
  ArrowUp: "VK_UP", ArrowDown: "VK_DOWN", Control: "VK_CONTROL", Shift: "VK_SHIFT",
  Alt: "VK_MENU", Meta: "Meta", OS: "Meta", AltGraph: "RAlt", ContextMenu: "Apps",
  PrintScreen: "VK_SNAPSHOT",
};
const rightKeys: Record<string, string> = { ControlRight: "RControl", ShiftRight: "RShift", AltRight: "RAlt", MetaRight: "RWin" };

export async function createManagedRemote(options: ManagedRemoteOptions): Promise<ManagedRemote> {
  const { canvas, apiBaseURL, launchSession, onEvent } = options;
  const target = Object.freeze({ ...options.target });
  if (!target.id || !target.server || !/^[a-f0-9]{32}$/.test(launchSession)) throw new Error("远程连接配置无效");
  const webClient = (apiBaseURL.origin === location.origin ? "" : apiBaseURL.origin) + "/webclient";
  await ready(webClient);
  let closed = false;
  let running = false;
  let attempt = 0;
  let failed = false;
  let permissions: Record<string, boolean> = {};
  let audioWorker: Worker | undefined;
  let player: any;
  let connection: Connection;
  const pressedKeys = new Map<string, string>();
  const pressedButtons = new Set<number>();
  const cursors = new Map<number, { url: string; hotx: number; hoty: number }>();
  const sink = (window as any).YUVCanvas.attach(canvas);
  const inputDisplay = () => {
    const peer = connection._peerInfo;
    if (!peer) return;
    const screen = peer.displays[peer.current_display];
    // Wayland uses logical coordinates. macOS converts Retina coordinates on the peer.
    if (!screen || peer.platform !== "Linux" || screen.scale <= 1) return screen;
    const { x, y, width, height, scale } = screen;
    return { x, y, width: Math.floor(width / scale), height: Math.floor(height / scale) };
  };
  const emit = (name: string, value: Record<string, unknown> = {}) => {
    if (!closed) onEvent({ name, ...value });
  };
  const stopAudio = () => {
    audioWorker?.terminate();
    audioWorker = undefined;
    player?.destroy();
    player = undefined;
  };
  const releaseInput = () => {
    if (connection._ws?._status === "open") {
      for (const name of pressedKeys.values()) connection.inputKey(name, false, false, false, false, false, false);
      for (const button of pressedButtons) connection.inputMouse(button | 2);
    }
    pressedKeys.clear();
    pressedButtons.clear();
  };
  const runtime: ConnectionRuntime = {
    mode: "managed",
    managedTarget: target,
    ...managedSession(apiBaseURL, launchSession),
    getServerConf: () => undefined,
    getNetworkOption: () => null,
    getPeers: () => ({}),
    isCurrent: () => !closed,
    isDesktop: () => true,
    msgbox: (type, title, text) => {
      if (type === "error") { failed = true; releaseInput(); connection.close(); stopAudio(); }
      emit("msgbox", { type, title, text });
    },
    draw: (frame) => {
      if (closed) return;
      sink.drawFrame(frame);
      emit("frame", { width: canvas.width, height: canvas.height });
    },
    pushEvent: (name, value) => {
      if (name === "switch_display" && connection._peerInfo) {
        const peer = connection._peerInfo;
        peer.current_display = value.display;
        peer.resolutions = value.resolutions;
        const screen = peer.displays[value.display];
        if (screen) Object.assign(screen, { x: value.x, y: value.y, width: value.width, height: value.height, cursor_embedded: value.cursor_embedded });
      }
      if (name === "permission") {
        Object.assign(permissions, value);
        if (value.keyboard === false) releaseInput();
        if (value.audio === false) stopAudio();
      }
      if (name === "cursor_position") {
        const screen = inputDisplay();
        if (screen?.width && screen.height) {
          emit(name, { x: (value.x - screen.x) / screen.width, y: (value.y - screen.y) / screen.height });
        }
        return;
      }
      if (name === "cursor_data" && value.width > 0 && value.height > 0 && value.colors?.length === value.width * value.height * 4) {
        const image = document.createElement("canvas");
        image.width = value.width;
        image.height = value.height;
        const context = image.getContext("2d");
        if (context) {
          context.putImageData(new ImageData(new Uint8ClampedArray(value.colors), value.width, value.height), 0, 0);
          cursors.set(value.id, { url: image.toDataURL(), hotx: value.hotx, hoty: value.hoty });
        }
      }
      if (name === "cursor_data" || name === "cursor_id") {
        const cursor = cursors.get(value.id);
        canvas.style.cursor = cursor ? `url("${cursor.url}") ${cursor.hotx} ${cursor.hoty}, default` : "default";
        emit("cursor_shape", cursor);
        return;
      }
      emit(name, value);
    },
    copyToClipboard: (text) => {
      if (permissions.keyboard !== false && permissions.clipboard !== false && !connection.getOption("disable-clipboard")) emit("clipboard", { text });
    },
    initAudio: (channels, sampleRate) => {
      stopAudio();
      if (closed || permissions.audio === false) return;
      try {
        player = new PCMPlayer({ channels, sampleRate, inputCodec: "Int16", flushTime: 250 });
        player.volume(connection.getOption("disable-audio") ? 0 : 1);
        const worker = createAudioWorker(webClient);
        audioWorker = worker;
        worker.onmessage = (event) => { if (!closed && audioWorker === worker && player) player.feed(event.data); };
        worker.onerror = () => { if (audioWorker === worker) { stopAudio(); emit("audio_error", { text: "远程音频不可用" }); } };
        worker.postMessage({ channels, sampleRate });
      } catch { stopAudio(); emit("audio_error", { text: "远程音频不可用" }); }
    },
    playAudio: (packet) => { if (!closed && !connection.getOption("disable-audio")) audioWorker?.postMessage(packet, [packet.buffer]); },
  };
  connection = new Connection(runtime);
  connection._options["disable-audio"] = options.muted;
  connection._options["disable-clipboard"] = options.disableClipboard;
  const connected = () => !closed && Boolean(connection._peerInfo) && connection._ws?._status === "open";
  const canInput = () => connected() && permissions.keyboard !== false;
  const resumeAudio = () => { if (player?.audioCtx?.state === "suspended") void player.continue().catch(() => undefined); };
  const session: ManagedRemote = {
    async start() {
      if (closed) throw new Error("会话已关闭");
      if (running) { releaseInput(); connection.close(); }
      const current = ++attempt;
      stopAudio();
      cursors.clear();
      canvas.style.cursor = "default";
      permissions = {};
      failed = false;
      running = true;
      emit("msgbox", { type: "connecting", title: "正在连接", text: "" });
      await connection.start(target.id);
      if (!closed && current === attempt) {
        releaseInput();
        connection.close();
        stopAudio();
        running = false;
        if (!failed) emit("close");
      }
    },
    close() {
      if (closed) return;
      releaseInput();
      closed = true;
      attempt++;
      connection.close();
      stopAudio();
      cursors.clear();
      canvas.style.cursor = "default";
      window.removeEventListener("storage", changedSession);
      const gl = canvas.getContext("webgl");
      gl?.getExtension("WEBGL_lose_context")?.loseContext();
      canvas.width = canvas.height = 0;
    },
    login(password, remember) {
      if (closed || !connection._hash || !password) return;
      connection.setRemember(remember);
      connection.login(password);
    },
    key(value, down, modifiers, code) {
      if (!canInput()) return;
      const physical = code || value;
      const name = pressedKeys.get(physical) || rightKeys[code] || browserKeys[value] || value;
      if (name.length !== 1 && controlKeyFromJSON(KEY_MAP[name] || name) === ControlKey.UNRECOGNIZED) return;
      if (down) pressedKeys.set(physical, name);
      else if (!pressedKeys.delete(physical)) return;
      resumeAudio();
      connection.inputKey(name, down, false, modifiers.alt, modifiers.ctrl, modifiers.shift, modifiers.meta);
    },
    mouse(mask, x, y, modifiers) {
      if (!canInput()) return;
      const kind = mask & 7;
      const button = mask & ~7;
      if (kind === 1) pressedButtons.add(button);
      else if (kind === 2) pressedButtons.delete(button);
      if (kind !== 3) {
        const screen = inputDisplay();
        if (screen) {
          x = Math.max(0, Math.min(screen.width - 1, Math.round(x * screen.width / Math.max(1, canvas.width)))) + screen.x;
          y = Math.max(0, Math.min(screen.height - 1, Math.round(y * screen.height / Math.max(1, canvas.height)))) + screen.y;
        }
      }
      resumeAudio();
      if (kind === 1 || kind === 2) {
        connection.inputMouse(0, x, y, modifiers.alt, modifiers.ctrl, modifiers.shift, modifiers.meta);
        x = y = 0;
      }
      connection.inputMouse(mask, x, y, modifiers.alt, modifiers.ctrl, modifiers.shift, modifiers.meta);
    },
    text(value) { if (canInput() && value) connection.inputString(value); },
    releaseInput,
    refresh() { if (!closed) connection.refresh(); },
    switchDisplay(index) {
      if (!closed && connection._peerInfo?.displays[index]) { releaseInput(); connection.switchDisplay(index); }
    },
    changeResolution(display, index) {
      const resolution = connection._peerInfo?.resolutions?.resolutions[index];
      if (!canInput() || display !== connection._peerInfo?.current_display || !resolution) return;
      releaseInput();
      connection._ws?.sendMessage({ misc: { change_display_resolution: { display, resolution } } });
    },
    ctrlAltDel() { if (canInput()) connection.ctrlAltDel(); },
    lockScreen() { if (canInput()) connection.lockScreen(); },
    restart() {
      if (canInput() && permissions.restart !== false) connection._ws?.sendMessage({ misc: { restart_remote_device: true } });
    },
    chat(text) {
      if (connected() && text.trim()) connection._ws?.sendMessage({ misc: { chat_message: { text } } });
    },
    setRecording(active) {
      if (connected() && (!active || permissions.recording !== false)) connection._ws?.sendMessage({ misc: { client_record_status: active } });
    },
    setQuality(quality, fps) {
      if (!connected()) return;
      if (typeof quality === "number") {
        connection._ws?.sendMessage({ misc: { option: { custom_image_quality: quality << 8, custom_fps: fps } } });
      } else {
        connection.setImageQuality(quality, fps);
      }
    },
    setOption(name, enabled) {
      if (!connected() || Boolean(connection.getOption(name)) === enabled) return;
      if (name === "lock-after-session-end" && enabled && permissions.keyboard === false) return;
      connection.toggleOption(name);
      if (name === "disable-audio") {
        player?.volume(enabled ? 0 : 1);
        if (!enabled) resumeAudio();
      }
    },
  };
  const changedSession = (event: StorageEvent) => {
    if (event.storageArea === localStorage && (event.key === "capylink-web-token" || event.key === null) && !runtime.readManagedToken()) {
      emit("msgbox", { type: "error", title: "登录状态已变化", text: "请重新登录后再连接。" });
      session.close();
    }
  };
  window.addEventListener("storage", changedSession);
  return session;
}
