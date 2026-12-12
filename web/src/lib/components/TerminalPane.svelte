<script lang="ts">
  import { onDestroy, onMount } from 'svelte';
  import { Terminal } from '@xterm/xterm';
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
    handleTerminalFontZoomShortcut,
    handleTerminalJumpShortcut,
    isCtrlV,
    isShiftEnter,
    isTerminalPassthroughShortcut,
  } from '../utils/terminalKeys';
  import {
    attachTerminalImeGuard,
    type TerminalImeGuard,
    type XtermGuardTarget,
  } from '../utils/terminalImeGuard';
  import {
    createTerminalSyncCoalescer,
    type TerminalSyncCoalescer,
  } from '../utils/terminalSyncCoalescer';
  import { TERMINAL_FONT_FAMILY, resolveTerminalTheme } from '../utils/terminalTheme';

  let { tmuxSessionId }: { tmuxSessionId: string } = $props();

  let containerEl: HTMLDivElement | undefined = $state();
  let uploadingImage = $state(false);
  let term: Terminal | null = null;
  let fitAddon: FitAddon | null = null;
  let webglAddon: WebglAddon | null = null;
  let syncCoalescer: TerminalSyncCoalescer | null = null;
  let imeGuard: TerminalImeGuard | null = null;
  let ws: WebSocket | null = null;
  let resizeObserver: ResizeObserver | null = null;
  let resizeTimer: ReturnType<typeof setTimeout> | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let pingTimer: ReturnType<typeof setInterval> | null = null;
  let destroyed = false;
  let sessionEnded = false;
  let pendingResizeAfterComposition = false;
  let reconnectAttempt = 0;

  const textEncoder = new TextEncoder();

  const activeTheme = $derived(
    resolveTerminalTheme(appStore.preferences.terminal_theme, appStore.preferences.theme),
  );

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
    if (imeGuard?.isComposing()) {
      pendingResizeAfterComposition = true;
      return;
    }
    try {
      fitAddon.fit();
      sendResize(term.cols, term.rows);
      imeGuard?.invalidatePosition();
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
      syncCoalescer?.reset();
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
        const chunk = new Uint8Array(ev.data);
        if (syncCoalescer) {
          syncCoalescer.push(chunk);
        } else {
          term.write(chunk);
        }
        return;
      }
      if (typeof ev.data === 'string') {
        try {
          const msg = JSON.parse(ev.data) as { type?: string; reason?: string };
          if (msg.type === 'closed') {
            sessionEnded = true;
            syncCoalescer?.flush();
            appStore.wsStatus = 'disconnected';
            term.write(`\r\n\x1b[90m[agentmux] terminal closed (${msg.reason || 'ended'})\x1b[0m\r\n`);
            void appStore.refreshTree(false);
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
      syncCoalescer?.flush();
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
      fontFamily: TERMINAL_FONT_FAMILY,
      lineHeight: 1.0,
      customGlyphs: true,
      theme: resolveTerminalTheme(
        appStore.preferences.terminal_theme,
        appStore.preferences.theme,
      ),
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

    syncCoalescer = createTerminalSyncCoalescer({
      onFlush: (chunk) => {
        if (!destroyed && term) {
          term.write(chunk);
        }
      },
    });

    imeGuard = attachTerminalImeGuard(
      terminal as unknown as XtermGuardTarget,
      containerEl,
      {
        onCompositionEnd: () => {
          if (pendingResizeAfterComposition) {
            pendingResizeAfterComposition = false;
            scheduleResize();
          }
        },
      },
    );

    terminal.attachCustomKeyEventHandler((ev: KeyboardEvent) => {
      if (handleTerminalJumpShortcut(ev, () => void appStore.jumpToNextUrgent())) {
        return false;
      }

      if (
        handleTerminalFontZoomShortcut(ev, (delta) => {
          appStore.adjustFontSize(delta, true);
        })
      ) {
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
    const nextTheme = activeTheme;
    if (term) {
      let changed = false;
      if (term.options.fontSize !== fontSize) {
        term.options.fontSize = fontSize;
        changed = true;
      }
      term.options.theme = nextTheme;
      if (changed) {
        imeGuard?.invalidatePosition();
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
    syncCoalescer?.dispose();
    syncCoalescer = null;
    imeGuard?.dispose();
    imeGuard = null;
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

<div class="terminal-outer" style="--term-bg: {activeTheme.background || '#faf9de'}">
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
    background: var(--term-bg, #faf9de);
    padding: 4px 6px;
    box-sizing: border-box;
    display: flex;
  }

  .terminal-container {
    flex: 1;
    min-width: 0;
    min-height: 0;
    overflow: hidden;
    background: var(--term-bg, #faf9de);
  }

  .terminal-container :global(.xterm),
  .terminal-container :global(.xterm-viewport) {
    height: 100%;
    background-color: var(--term-bg, #faf9de) !important;
  }

  .terminal-container:global(.ime-anchor-locked) :global(.xterm-helper-textarea),
  .terminal-container:global(.ime-anchor-locked) :global(.composition-view) {
    left: var(--ime-lock-left) !important;
    top: var(--ime-lock-top) !important;
  }

  .upload-banner {
    position: absolute;
    right: 16px;
    bottom: 16px;
    background: var(--surface-elevated);
    border: 1px solid var(--accent-border);
    color: var(--ink-primary);
    font-size: 12px;
    padding: 7px 12px;
    border-radius: var(--radius-md);
    box-shadow: var(--shadow-popover);
    z-index: 20;
  }
</style>
