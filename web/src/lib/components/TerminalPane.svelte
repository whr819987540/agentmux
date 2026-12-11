<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { Terminal, type ITheme } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import { Unicode11Addon } from '@xterm/addon-unicode11';
  import { ClipboardAddon } from '@xterm/addon-clipboard';
  import { WebglAddon } from '@xterm/addon-webgl';
  import '@xterm/xterm/css/xterm.css';

  import { buildWsUrl, getStoredToken, uploadClipboardImage } from '../api';
  import { appStore } from '../stores/app.svelte';
  import {
    CSI_U_SHIFT_ENTER,
    CTRL_C_SEQ,
    decideCtrlC,
    extractPastePayload,
    formatUploadedPathForTerminal,
    isCtrlV,
    isJumpUrgentShortcut,
    isShiftEnter,
    isTerminalPassthroughShortcut,
  } from '../utils/terminalKeys';

  let { tmuxSessionId }: { tmuxSessionId: string } = $props();

  let containerEl: HTMLDivElement | undefined = $state();
  let uploadingImage = $state(false);
  let term: Terminal | null = null;
  let fitAddon: FitAddon | null = null;
  let webglAddon: WebglAddon | null = null;
  let ws: WebSocket | null = null;
  let resizeObserver: ResizeObserver | null = null;
  let resizeTimer: ReturnType<typeof setTimeout> | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let pingTimer: ReturnType<typeof setInterval> | null = null;
  let destroyed = false;
  let sessionEnded = false;
  let reconnectAttempt = 0;

  const textEncoder = new TextEncoder();

  const DARK_THEME: ITheme = {
    background: '#0d1117',
    foreground: '#e6edf3',
    cursor: '#58a6ff',
    cursorAccent: '#0d1117',
    selectionBackground: 'rgba(88, 166, 255, 0.32)',
    black: '#484f58',
    red: '#ff7b72',
    green: '#3fb950',
    yellow: '#d29922',
    blue: '#58a6ff',
    magenta: '#bc8cff',
    cyan: '#39c5cf',
    white: '#b1bac4',
    brightBlack: '#6e7681',
    brightRed: '#ffa198',
    brightGreen: '#56d364',
    brightYellow: '#e3b341',
    brightBlue: '#79c0ff',
    brightMagenta: '#d2a8ff',
    brightCyan: '#56d4dd',
    brightWhite: '#f0f6fc',
  };

  const LIGHT_THEME: ITheme = {
    background: '#ffffff',
    foreground: '#1f2328',
    cursor: '#0969da',
    cursorAccent: '#ffffff',
    selectionBackground: 'rgba(9, 105, 218, 0.22)',
    black: '#24292f',
    red: '#cf222e',
    green: '#116329',
    yellow: '#4d2d00',
    blue: '#0969da',
    magenta: '#8250df',
    cyan: '#1b7c83',
    white: '#6e7781',
    brightBlack: '#57606a',
    brightRed: '#a40e26',
    brightGreen: '#1a7f37',
    brightYellow: '#633c01',
    brightBlue: '#218bff',
    brightMagenta: '#a475f9',
    brightCyan: '#3192aa',
    brightWhite: '#8c959f',
  };

  function getTheme(mode: 'light' | 'dark'): ITheme {
    return mode === 'light' ? LIGHT_THEME : DARK_THEME;
  }

  function sendBinaryText(text: string): void {
    if (!ws || ws.readyState !== WebSocket.OPEN || !text) return;
    ws.send(textEncoder.encode(text));
  }

  function sendResize(cols: number, rows: number): void {
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    ws.send(JSON.stringify({ type: 'resize', cols, rows }));
  }

  function fitAndResize(): void {
    if (!term || !fitAddon) return;
    try {
      fitAddon.fit();
      sendResize(term.cols, term.rows);
    } catch {
      // ignore fit errors during teardown
    }
  }

  function scheduleResize(): void {
    if (resizeTimer) clearTimeout(resizeTimer);
    resizeTimer = setTimeout(() => {
      fitAndResize();
    }, 50);
  }

  async function uploadAndInsertImage(blob: Blob, filename = 'clipboard.png'): Promise<void> {
    uploadingImage = true;
    try {
      const remotePath = await uploadClipboardImage(blob, filename);
      const formatted = formatUploadedPathForTerminal(remotePath);
      if (formatted) {
        sendBinaryText(formatted);
      }
      appStore.showToast(`图片已上传: ${remotePath}`, 2500);
    } catch (err) {
      appStore.showToast(
        err instanceof Error ? `图片上传失败: ${err.message}` : '图片上传失败',
      );
    } finally {
      uploadingImage = false;
      term?.focus();
    }
  }

  async function fallbackNavigatorClipboardPaste(): Promise<void> {
    if (!navigator.clipboard) return;
    try {
      if (typeof navigator.clipboard.read === 'function') {
        const items = await navigator.clipboard.read();
        for (const item of items) {
          const imgType = item.types.find((t) => t.startsWith('image/'));
          if (imgType) {
            const blob = await item.getType(imgType);
            await uploadAndInsertImage(blob, `clipboard.${imgType.split('/')[1] || 'png'}`);
            return;
          }
        }
      }
      if (typeof navigator.clipboard.readText === 'function') {
        const text = await navigator.clipboard.readText();
        if (text && term) {
          term.paste(text);
        }
      }
    } catch {
      // clipboard permission denied
    }
  }

  function handlePasteEvent(ev: ClipboardEvent): void {
    const payload = extractPastePayload(ev.clipboardData);
    if (payload.kind === 'image' && payload.file) {
      ev.preventDefault();
      ev.stopPropagation();
      void uploadAndInsertImage(payload.file, payload.file.name || 'clipboard.png');
      return;
    }
    if (payload.kind === 'text' && payload.text) {
      ev.preventDefault();
      ev.stopPropagation();
      term?.paste(payload.text);
      return;
    }
    ev.preventDefault();
    ev.stopPropagation();
    void fallbackNavigatorClipboardPaste();
  }

  function connectWebSocket(): void {
    if (destroyed || !term || !tmuxSessionId) return;
    const token = getStoredToken();
    if (!token) {
      appStore.wsStatus = 'disconnected';
      return;
    }

    const url = buildWsUrl(tmuxSessionId, token, term.cols || 120, term.rows || 40);
    appStore.wsStatus = reconnectAttempt > 0 ? 'reconnecting' : 'disconnected';

    const socket = new WebSocket(url);
    socket.binaryType = 'arraybuffer';
    ws = socket;

    socket.onopen = () => {
      if (ws !== socket || destroyed) {
        socket.close();
        return;
      }
      reconnectAttempt = 0;
      appStore.wsStatus = 'connected';
      fitAndResize();
      term?.focus();

      if (pingTimer) clearInterval(pingTimer);
      pingTimer = setInterval(() => {
        if (socket.readyState === WebSocket.OPEN) {
          socket.send(JSON.stringify({ type: 'ping' }));
        }
      }, 25000);
    };

    socket.onmessage = (ev: MessageEvent) => {
      if (ws !== socket || destroyed || !term) return;
      if (ev.data instanceof ArrayBuffer) {
        term.write(new Uint8Array(ev.data));
        return;
      }
      if (typeof ev.data === 'string') {
        try {
          const msg = JSON.parse(ev.data) as { type?: string; reason?: string };
          if (msg.type === 'closed') {
            sessionEnded = true;
            appStore.wsStatus = 'disconnected';
            term.write(`\r\n\x1b[90m[agentmux] terminal closed (${msg.reason || 'ended'})\x1b[0m\r\n`);
          }
        } catch {
          // ignore non-json text
        }
      }
    };

    socket.onerror = () => {
      // onclose will handle reconnect
    };

    socket.onclose = () => {
      if (pingTimer) {
        clearInterval(pingTimer);
        pingTimer = null;
      }
      if (ws === socket) {
        ws = null;
      }
      if (destroyed || sessionEnded) {
        appStore.wsStatus = 'disconnected';
        return;
      }
      appStore.wsStatus = 'reconnecting';
      const delay = Math.min(8000, 1000 * Math.pow(2, reconnectAttempt));
      reconnectAttempt += 1;
      if (reconnectTimer) clearTimeout(reconnectTimer);
      reconnectTimer = setTimeout(() => {
        connectWebSocket();
      }, delay);
    };
  }

  onMount(() => {
    if (!containerEl) return;

    const terminal = new Terminal({
      fontSize: appStore.preferences.font_size || 14,
      fontFamily:
        "'JetBrains Mono', 'Cascadia Mono', 'Fira Code', 'Sarasa Mono SC', ui-monospace, SFMono-Regular, Menlo, Consolas, monospace",
      theme: getTheme(appStore.preferences.theme || 'dark'),
      cursorBlink: true,
      allowProposedApi: true,
      scrollback: 5000,
      macOptionIsMeta: true,
    });
    term = terminal;

    const fit = new FitAddon();
    fitAddon = fit;
    terminal.loadAddon(fit);

    const unicode11 = new Unicode11Addon();
    terminal.loadAddon(unicode11);
    terminal.unicode.activeVersion = '11';

    const clipboardAddon = new ClipboardAddon();
    terminal.loadAddon(clipboardAddon);

    terminal.open(containerEl);

    try {
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => {
        try {
          webgl.dispose();
        } catch {
          // ignore
        }
        webglAddon = null;
      });
      terminal.loadAddon(webgl);
      webglAddon = webgl;
    } catch {
      // Graceful fallback to default canvas/DOM renderer
      webglAddon = null;
    }

    terminal.attachCustomKeyEventHandler((ev: KeyboardEvent) => {
      if (isJumpUrgentShortcut(ev)) {
        if (ev.type === 'keydown') {
          ev.preventDefault();
          void appStore.jumpToNextUrgent();
        }
        return false;
      }

      if (isShiftEnter(ev)) {
        if (ev.type === 'keydown') {
          ev.preventDefault();
          sendBinaryText(CSI_U_SHIFT_ENTER);
        }
        return false;
      }

      if (ev.ctrlKey && !ev.altKey && !ev.metaKey && ev.key.toLowerCase() === 'c') {
        if (ev.type !== 'keydown') return false;
        const decision = decideCtrlC(
          ev,
          terminal.hasSelection(),
          terminal.getSelection(),
        );
        if (decision.action === 'copy') {
          ev.preventDefault();
          void navigator.clipboard?.writeText(decision.text).catch(() => {});
          terminal.clearSelection();
          return false;
        }
        if (decision.action === 'sigint') {
          ev.preventDefault();
          sendBinaryText(CTRL_C_SEQ);
          return false;
        }
        return false;
      }

      if (isCtrlV(ev)) {
        // Return false so xterm doesn't emit ^V; allow browser paste event to fire
        return false;
      }

      if (isTerminalPassthroughShortcut(ev)) {
        if (ev.type === 'keydown') {
          ev.preventDefault();
        }
        return true;
      }

      return true;
    });

    terminal.onData((data) => {
      sendBinaryText(data);
    });

    terminal.onBinary((data) => {
      if (!ws || ws.readyState !== WebSocket.OPEN) return;
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) {
        bytes[i] = data.charCodeAt(i) & 0xff;
      }
      ws.send(bytes);
    });

    containerEl.addEventListener('paste', handlePasteEvent, true);

    fit.fit();
    resizeObserver = new ResizeObserver(() => {
      scheduleResize();
    });
    resizeObserver.observe(containerEl);

    connectWebSocket();
  });

  $effect(() => {
    const fontSize = appStore.preferences.font_size || 14;
    const themeMode = appStore.preferences.theme || 'dark';
    if (term) {
      let changed = false;
      if (term.options.fontSize !== fontSize) {
        term.options.fontSize = fontSize;
        changed = true;
      }
      term.options.theme = getTheme(themeMode);
      if (changed) {
        scheduleResize();
      }
    }
  });

  onDestroy(() => {
    destroyed = true;
    if (resizeTimer) clearTimeout(resizeTimer);
    if (reconnectTimer) clearTimeout(reconnectTimer);
    if (pingTimer) clearInterval(pingTimer);
    resizeObserver?.disconnect();
    containerEl?.removeEventListener('paste', handlePasteEvent, true);
    if (ws) {
      try {
        ws.close();
      } catch {
        // ignore
      }
      ws = null;
    }
    try {
      webglAddon?.dispose();
    } catch {
      // ignore
    }
    term?.dispose();
    term = null;
    appStore.wsStatus = 'disconnected';
  });
</script>

<div class="terminal-outer">
  <div
    class="terminal-container"
    bind:this={containerEl}
    onclick={() => term?.focus()}
    role="presentation"
  ></div>

  {#if uploadingImage}
    <div class="upload-banner">正在上传剪贴板图片...</div>
  {/if}
</div>

<style>
  .terminal-outer {
    position: relative;
    flex: 1;
    min-height: 0;
    width: 100%;
    background: var(--bg-terminal);
    padding: 6px 8px;
    box-sizing: border-box;
    display: flex;
  }

  .terminal-container {
    flex: 1;
    min-width: 0;
    min-height: 0;
    overflow: hidden;
  }

  .terminal-container :global(.xterm) {
    height: 100%;
  }

  .upload-banner {
    position: absolute;
    right: 16px;
    bottom: 16px;
    background: var(--bg-panel);
    border: 1px solid var(--accent);
    color: var(--text-primary);
    font-size: 12px;
    padding: 6px 12px;
    border-radius: 8px;
    box-shadow: 0 8px 24px rgba(0, 0, 0, 0.3);
    z-index: 20;
  }
</style>
