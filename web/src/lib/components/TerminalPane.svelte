<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import { Terminal } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import { Unicode11Addon } from '@xterm/addon-unicode11';
  import { ClipboardAddon } from '@xterm/addon-clipboard';
  import { WebglAddon } from '@xterm/addon-webgl';
  import '@xterm/xterm/css/xterm.css';

  import { buildWsUrl, uploadClipboardImage } from '../api';
  import { appStore } from '../stores/app.svelte';
  import {
    CSI_U_SHIFT_ENTER,
    CTRL_C_SEQ,
    decideCtrlC,
    extractClipboardItemsPayload,
    extractPastePayload,
    formatUploadedPathForTerminal,
    isCtrlV,
    isShiftEnter,
    isTerminalPassthroughShortcut,
  } from '../utils/terminalKeys';
  import { handleTerminalShortcut } from '../utils/shortcuts';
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
  import { shouldAutoFocusTerminal } from '../utils/terminalFocus';
  import { createTerminalClipboardProvider } from '../utils/terminalClipboard';
  import {
    MAX_WS_INPUT_CHUNK_BYTES,
    chunkBinaryBytes,
    chunkUtf8Text,
    handleClosedControlMessage,
    shouldScheduleAutoReconnect,
    type TerminalClosedKind,
  } from '../utils/terminalTransport';

  let { tmuxSessionId }: { tmuxSessionId: string } = $props();
  // Capture an immutable snapshot of this pane's session ID at init so Svelte 5's
  // reactive prop getter cannot change out from under us during {#key} swaps (M-11).
  const paneTmuxSessionId = untrack(() => tmuxSessionId);

  let containerEl: HTMLDivElement | undefined = $state();
  let uploadingImage = $state(false);
  let closedKind = $state<TerminalClosedKind>('none');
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
  let mounted = false;
  let pendingResizeAfterComposition = false;
  let reconnectAttempt = 0;
  let lastAuthGeneration = appStore.authGeneration;
  let pausedForAuth = false;
  // R2-M-10: the pane is keyed on the selected session, so mounting it means the user
  // (or a notification jump) just selected this node. That intent covers the first
  // connection attempt only; later reconnects must not pull focus away from the user.
  let explicitFocusIntent = true;

  const textEncoder = new TextEncoder();

  const activeTheme = $derived(
    resolveTerminalTheme(appStore.preferences.terminal_theme, appStore.preferences.theme),
  );

  function sendBinaryText(text: string): void {
    if (!ws || ws.readyState !== WebSocket.OPEN || !text) return;
    const chunks = chunkUtf8Text(text, MAX_WS_INPUT_CHUNK_BYTES, textEncoder);
    for (const chunk of chunks) {
      if (!ws || ws.readyState !== WebSocket.OPEN) break;
      ws.send(chunk);
    }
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

  /**
   * R2-M-10: Focus xterm only when it cannot steal keystrokes from somewhere else:
   * never behind a blocking modal, and never away from an input outside the terminal.
   */
  function maybeAutoFocusTerminal(explicitIntent: boolean): void {
    if (!term || destroyed) return;
    if (
      shouldAutoFocusTerminal({
        blockingModalOpen: appStore.hasBlockingModalOpen,
        activeElement: typeof document !== 'undefined' ? document.activeElement : null,
        container: containerEl,
        explicitIntent,
      })
    ) {
      term.focus();
    }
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
      maybeAutoFocusTerminal(false);
    }
  }

  async function fallbackNavigatorClipboardPaste(): Promise<void> {
    if (!navigator.clipboard) return;
    try {
      if (typeof navigator.clipboard.read === 'function') {
        // R2-L-20: non-empty text wins over an accompanying bitmap.
        const payload = await extractClipboardItemsPayload(await navigator.clipboard.read());
        if (payload.kind === 'text') {
          term?.paste(payload.text);
          return;
        }
        if (payload.kind === 'image') {
          await uploadAndInsertImage(
            payload.blob,
            `clipboard.${payload.type.split('/')[1] || 'png'}`,
          );
          return;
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

  function suspendWebSocketForAuthLock(): void {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    if (pingTimer) {
      clearInterval(pingTimer);
      pingTimer = null;
    }
    if (ws) {
      const prev = ws;
      ws = null;
      try {
        prev.close();
      } catch {
        // ignore
      }
    }
    reconnectAttempt = 0;
    if (!destroyed) {
      appStore.wsStatus = 'disconnected';
    }
  }

  function handleManualReconnect(): void {
    if (destroyed || !term || !paneTmuxSessionId || !appStore.authAuthenticated) return;
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    closedKind = 'none';
    reconnectAttempt = 0;
    // Clicking 重新连接 is an explicit request to use this terminal again.
    explicitFocusIntent = true;
    if (ws) {
      const prev = ws;
      ws = null;
      try {
        prev.close();
      } catch {
        // ignore
      }
    }
    connectWebSocket();
  }

  function connectWebSocket(): void {
    if (destroyed || !term || !paneTmuxSessionId) return;
    if (!appStore.authAuthenticated) {
      pausedForAuth = true;
      appStore.wsStatus = 'disconnected';
      return;
    }
    // R2-M-02: the handshake is authenticated by the HttpOnly session cookie, never a URL token.
    const url = buildWsUrl(paneTmuxSessionId, term.cols || 120, term.rows || 40);
    appStore.wsStatus = reconnectAttempt > 0 ? 'reconnecting' : 'disconnected';

    const socket = new WebSocket(url);
    socket.binaryType = 'arraybuffer';
    ws = socket;

    socket.onopen = () => {
      if (destroyed || ws !== socket) {
        socket.close();
        return;
      }
      if (!appStore.authAuthenticated) {
        pausedForAuth = true;
        suspendWebSocketForAuthLock();
        return;
      }
      closedKind = 'none';
      reconnectAttempt = 0;
      syncCoalescer?.reset();
      appStore.wsStatus = 'connected';
      fitAndResize();
      const explicitIntent = explicitFocusIntent;
      explicitFocusIntent = false;
      maybeAutoFocusTerminal(explicitIntent);

      if (pingTimer) clearInterval(pingTimer);
      pingTimer = setInterval(() => {
        if (socket.readyState === WebSocket.OPEN) {
          socket.send(JSON.stringify({ type: 'ping' }));
        }
      }, 25000);
    };

    socket.onmessage = (ev: MessageEvent) => {
      if (destroyed || ws !== socket || !term) return;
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
            const decision = handleClosedControlMessage(msg.reason);
            closedKind = decision.closedKind;
            if (reconnectTimer) {
              clearTimeout(reconnectTimer);
              reconnectTimer = null;
            }
            syncCoalescer?.flush();
            appStore.wsStatus = 'disconnected';
            term.write(decision.terminalNotice);
            if (decision.shouldRefreshTree) {
              void appStore.refreshTree(false);
            }
          }
        } catch {
          // ignore non-json text
        }
      }
    };

    socket.onerror = () => {
      if (destroyed || ws !== socket) return;
      // onclose will handle reconnect
    };

    socket.onclose = () => {
      if (destroyed || ws !== socket) {
        return;
      }
      syncCoalescer?.flush();
      if (pingTimer) {
        clearInterval(pingTimer);
        pingTimer = null;
      }
      ws = null;
      // A failed first attempt ends the selection intent: the retry is a background reconnect.
      explicitFocusIntent = false;
      if (!appStore.authAuthenticated) {
        pausedForAuth = true;
        appStore.wsStatus = 'disconnected';
        return;
      }
      if (!shouldScheduleAutoReconnect(destroyed, closedKind)) {
        appStore.wsStatus = 'disconnected';
        return;
      }
      appStore.wsStatus = 'reconnecting';
      const delay = Math.min(8000, 1000 * Math.pow(2, reconnectAttempt));
      reconnectAttempt += 1;
      if (reconnectTimer) clearTimeout(reconnectTimer);
      reconnectTimer = setTimeout(() => {
        if (
          destroyed ||
          !appStore.authAuthenticated ||
          !shouldScheduleAutoReconnect(destroyed, closedKind)
        ) {
          return;
        }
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

    // OSC 52: tmux's own copies carry an empty selection target, which the addon's
    // default provider drops (see terminalClipboard.ts).
    const clipboardAddon = new ClipboardAddon(undefined, createTerminalClipboardProvider());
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
      if (
        handleTerminalShortcut(
          ev,
          appStore.shortcuts,
          appStore.buildShortcutHandlers(),
          appStore.hasBlockingModalOpen,
        )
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
      if (!ws || ws.readyState !== WebSocket.OPEN || !data) return;
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) {
        bytes[i] = data.charCodeAt(i) & 0xff;
      }
      for (const chunk of chunkBinaryBytes(bytes, MAX_WS_INPUT_CHUNK_BYTES)) {
        if (!ws || ws.readyState !== WebSocket.OPEN) break;
        ws.send(chunk);
      }
    });

    containerEl.addEventListener('paste', handlePasteEvent, true);

    fit.fit();
    resizeObserver = new ResizeObserver(() => {
      scheduleResize();
    });
    resizeObserver.observe(containerEl);

    mounted = true;
    connectWebSocket();
  });

  $effect(() => {
    const authed = appStore.authAuthenticated;
    const generation = appStore.authGeneration;
    if (!mounted || destroyed) {
      lastAuthGeneration = generation;
      if (!authed) {
        pausedForAuth = true;
      }
      return;
    }

    if (!authed) {
      pausedForAuth = true;
      lastAuthGeneration = generation;
      suspendWebSocketForAuthLock();
      return;
    }

    const generationChanged = generation !== lastAuthGeneration;
    lastAuthGeneration = generation;

    if (pausedForAuth || generationChanged) {
      pausedForAuth = false;
      if (!shouldScheduleAutoReconnect(destroyed, closedKind)) {
        return;
      }
      if (reconnectTimer) {
        clearTimeout(reconnectTimer);
        reconnectTimer = null;
      }
      if (pingTimer) {
        clearInterval(pingTimer);
        pingTimer = null;
      }
      if (ws) {
        const prev = ws;
        ws = null;
        try {
          prev.close();
        } catch {
          // ignore
        }
      }
      reconnectAttempt = 0;
      connectWebSocket();
    }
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
    mounted = false;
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
    if (!appStore.selectedTmuxSessionID || appStore.selectedTmuxSessionID === paneTmuxSessionId) {
      appStore.wsStatus = 'disconnected';
    }
  });
</script>

<div class="terminal-outer" style="--term-bg: {activeTheme.background || '#faf9de'}">
  <div
    class="terminal-container"
    bind:this={containerEl}
    onclick={() => term?.focus()}
    role="presentation"
  ></div>

  {#if closedKind === 'detached'}
    <div class="terminal-status-banner detached" role="status" aria-live="polite">
      <div class="status-copy">
        <span class="status-dot"></span>
        <span>终端已被其他客户端接管，已暂停自动重连</span>
      </div>
      <button
        type="button"
        class="reconnect-btn"
        onclick={handleManualReconnect}
      >
        重新连接
      </button>
    </div>
  {:else if closedKind === 'ended'}
    <div class="terminal-status-banner ended" role="status" aria-live="polite">
      <div class="status-copy">
        <span class="status-dot"></span>
        <span>终端会话已结束</span>
      </div>
    </div>
  {/if}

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

  .terminal-status-banner {
    position: absolute;
    left: 50%;
    bottom: 18px;
    transform: translateX(-50%);
    display: flex;
    align-items: center;
    gap: 12px;
    max-width: calc(100% - 32px);
    background: var(--surface-elevated);
    border: 1px solid var(--border-strong);
    color: var(--ink-primary);
    font-size: 12.5px;
    padding: 8px 14px;
    border-radius: var(--radius-md);
    box-shadow: var(--shadow-popover);
    z-index: 25;
  }

  .terminal-status-banner.detached {
    border-color: var(--signal-waiting-border);
  }

  .terminal-status-banner.ended {
    border-color: var(--border-strong);
    color: var(--ink-secondary);
  }

  .status-copy {
    display: flex;
    align-items: center;
    gap: 8px;
    line-height: 1.4;
  }

  .status-dot {
    width: 7px;
    height: 7px;
    border-radius: 999px;
    flex-shrink: 0;
    background: var(--signal-idle);
  }

  .terminal-status-banner.detached .status-dot {
    background: var(--signal-waiting);
  }

  .reconnect-btn {
    flex-shrink: 0;
    background: var(--accent);
    color: var(--accent-ink);
    border: none;
    border-radius: var(--radius-sm);
    padding: 5px 12px;
    font-size: 12px;
    font-weight: 500;
    cursor: pointer;
    transition: background-color 0.14s ease;
  }

  .reconnect-btn:hover {
    background: var(--accent-hover);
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
