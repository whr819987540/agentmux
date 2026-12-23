<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import { Terminal } from '@xterm/xterm';
  import { FitAddon } from '@xterm/addon-fit';
  import { Unicode11Addon } from '@xterm/addon-unicode11';
  import { ClipboardAddon } from '@xterm/addon-clipboard';
  import { WebglAddon } from '@xterm/addon-webgl';
  import '@xterm/xterm/css/xterm.css';

  import { ApiError, buildWsUrl, uploadFile } from '../api';
  import { appStore } from '../stores/app.svelte';
  import {
    CSI_U_SHIFT_ENTER,
    CTRL_C_SEQ,
    decideCtrlC,
    extractClipboardItemsPayload,
    extractPastePayload,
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
  import { KEY_BAR_BUTTONS, keyBarSequence, type KeyBarKey } from '../utils/terminalKeyBar';
  import { createTerminalClipboardProvider } from '../utils/terminalClipboard';
  import {
    collectDroppedFiles,
    describeUploadProgress,
    effectiveUploadMaxMb,
    formatUploadedPathsForTerminal,
    hasDraggedFiles,
    joinNamesForToast,
    splitBySizeLimit,
    uploadFileName,
  } from '../utils/fileUpload';
  import {
    MAX_WS_INPUT_CHUNK_BYTES,
    chunkBinaryBytes,
    chunkUtf8Text,
    handleClosedControlMessage,
    shouldScheduleAutoReconnect,
    type TerminalClosedKind,
  } from '../utils/terminalTransport';
  import { isBrowserOffline, isPageHidden, reconnectDelayMs } from '../utils/reconnectBackoff';
  import {
    WEBGL_MAX_REBUILDS,
    releaseWebglContexts,
    webglRebuildDelayMs,
  } from '../utils/terminalWebgl';

  /** R3-H-03: the server answers every ping with a pong (internal/pty/manager.go). */
  const WS_PING_INTERVAL_MS = 15_000;
  /** R3-H-03: pings in a row without any frame back before the socket counts as dead. */
  const WS_MAX_UNANSWERED_PINGS = 2;
  /** R3-H-03: after `online` / the page is shown again, an open socket must answer this fast. */
  const WS_PROBE_TIMEOUT_MS = 5_000;
  /** R3-L-13: keys kept while the first connection opens (a fast typist's few seconds). */
  const PENDING_INPUT_MAX_BYTES = 4096;
  /** R3-L-13: an idle pane may paint nothing after attaching: drop "连接中…" after this. */
  const FIRST_OUTPUT_GRACE_MS = 1_500;

  let { tmuxSessionId, tmuxCreatedAt = 0 }: { tmuxSessionId: string; tmuxCreatedAt?: number } =
    $props();
  // Capture an immutable snapshot of this pane's session ID at init so Svelte 5's
  // reactive prop getter cannot change out from under us during {#key} swaps (M-11).
  const paneTmuxSessionId = untrack(() => tmuxSessionId);
  // R3-M-04: the session's tmux creation time, sent with every (re)connect so the server can
  // refuse a `$N` that now names another session. Unknown for a session created a moment ago:
  // adopted once the tree reports it for this pane's `$N` (it never changes afterwards; a
  // different session gets a new pane through the {#key}).
  let paneTmuxCreatedAt = untrack(() => tmuxCreatedAt) || 0;

  function currentTmuxCreatedAt(): number {
    if (!paneTmuxCreatedAt && appStore.selectedTmuxSessionID === paneTmuxSessionId) {
      paneTmuxCreatedAt = appStore.selectedTmuxCreatedAt || 0;
    }
    return paneTmuxCreatedAt;
  }

  let outerEl: HTMLDivElement | undefined = $state();
  let containerEl: HTMLDivElement | undefined = $state();
  let uploadStatus = $state<string | null>(null);
  let fileDragActive = $state(false);
  let fileDragWatchdog: ReturnType<typeof setTimeout> | null = null;
  // Uploads run one batch at a time so paths from separate drops/pastes never interleave.
  let uploadQueue: Promise<void> = Promise.resolve();
  let queuedUploadBatches = 0;
  // R4-webui-05: what became of files whose pane was gone before their paths could be typed.
  const orphanedUploads = { paths: [] as string[], skipped: [] as string[], problems: [] as string[] };
  let closedKind = $state<TerminalClosedKind>('none');
  let term: Terminal | null = null;
  let fitAddon: FitAddon | null = null;
  let webglAddon: WebglAddon | null = null;
  // R3-L-19: after a context loss the renderer is rebuilt (a few times) instead of staying on
  // the slow DOM renderer for the rest of the pane's life.
  let webglRebuilds = 0;
  let webglRebuildTimer: ReturnType<typeof setTimeout> | null = null;
  let webglRebuildWhenVisible = false;
  let syncCoalescer: TerminalSyncCoalescer | null = null;
  let imeGuard: TerminalImeGuard | null = null;
  let ws: WebSocket | null = null;
  let resizeObserver: ResizeObserver | null = null;
  let resizeTimer: ReturnType<typeof setTimeout> | null = null;
  let reconnectTimer: ReturnType<typeof setTimeout> | null = null;
  let pingTimer: ReturnType<typeof setInterval> | null = null;
  let probeTimer: ReturnType<typeof setTimeout> | null = null;
  let unansweredPings = 0;
  // R3-H-03: the connection dropped (or a keystroke found no open socket): the banner says
  // input is not being sent, instead of keys vanishing silently during a reconnect.
  let linkDown = $state(false);
  let inputDropped = $state(false);
  // R3-L-18: a reconnect is parked until the network is back or the page is visible again.
  let waitingForResume = $state<'offline' | 'hidden' | null>(null);
  // R3-L-13: the first connection of a newly selected terminal is still being set up (the pane
  // is blank): show "连接中…" and keep what the user types until the socket opens.
  let firstConnecting = $state(true);
  let firstOutputTimer: ReturnType<typeof setTimeout> | null = null;
  let pendingInput: Array<string | Uint8Array> = [];
  let pendingInputBytes = 0;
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
  const uploadMaxMb = $derived(effectiveUploadMaxMb(appStore.preferences.upload_max_mb));

  /** R3-H-03: input typed while no socket is open is lost: make that visible. */
  function noteDroppedInput(): void {
    if (!destroyed && closedKind === 'none') {
      inputDropped = true;
    }
  }

  /**
   * R3-L-13: keys typed before the first connection of this pane opens are kept (up to
   * PENDING_INPUT_MAX_BYTES) and sent once it opens. A reconnect does not buffer: after an
   * outage, replaying stale keys into a shell is worse than the "输入不会发送" banner.
   */
  function bufferEarlyInput(item: string | Uint8Array): boolean {
    if (!firstConnecting || !ws || ws.readyState !== WebSocket.CONNECTING) return false;
    const size = typeof item === 'string' ? textEncoder.encode(item).length : item.length;
    if (pendingInputBytes + size > PENDING_INPUT_MAX_BYTES) {
      noteDroppedInput();
      return true;
    }
    pendingInput.push(item);
    pendingInputBytes += size;
    return true;
  }

  function flushEarlyInput(): void {
    const items = pendingInput;
    pendingInput = [];
    pendingInputBytes = 0;
    for (const item of items) {
      if (typeof item === 'string') {
        sendBinaryText(item);
      } else {
        sendBinaryBytes(item);
      }
    }
  }

  function discardEarlyInput(): void {
    if (pendingInput.length > 0) noteDroppedInput();
    pendingInput = [];
    pendingInputBytes = 0;
  }

  function endFirstConnecting(): void {
    firstConnecting = false;
    if (firstOutputTimer) {
      clearTimeout(firstOutputTimer);
      firstOutputTimer = null;
    }
  }

  function sendBinaryBytes(bytes: Uint8Array): void {
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      if (!bufferEarlyInput(bytes)) noteDroppedInput();
      return;
    }
    for (const chunk of chunkBinaryBytes(bytes, MAX_WS_INPUT_CHUNK_BYTES)) {
      if (!ws || ws.readyState !== WebSocket.OPEN) break;
      ws.send(chunk);
    }
  }

  function sendBinaryText(text: string): void {
    if (!text) return;
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      if (!bufferEarlyInput(text)) noteDroppedInput();
      return;
    }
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
        touchInput: appStore.touchInput,
      })
    ) {
      term.focus();
    }
  }

  // R3-M-12: the key bar (touch screens and narrow windows) sends what a soft keyboard lacks,
  // on the same path as typed input. Pressing it must not take focus from the terminal (that
  // would close the soft keyboard), nor give it focus (that would open one).
  const showKeyBar = $derived(appStore.touchInput || appStore.narrowLayout);

  function sendKeyBarKey(id: KeyBarKey): void {
    if (!term || destroyed) return;
    sendBinaryText(keyBarSequence(id, term.modes?.applicationCursorKeysMode ?? false));
    term.scrollToBottom?.();
  }

  function keepFocus(e: Event): void {
    e.preventDefault();
  }

  function enqueueUploads(files: File[]): void {
    if (files.length === 0) return;
    queuedUploadBatches += 1;
    uploadQueue = uploadQueue
      .then(() => uploadAndInsertFiles(files))
      .catch(() => {})
      .then(() => {
        queuedUploadBatches -= 1;
        if (destroyed && queuedUploadBatches === 0) reportOrphanedUploads();
      });
  }

  /**
   * R4-webui-05: the user switched sessions while files were uploading. Nothing is typed into
   * any terminal, but where the uploaded files are, and which ones never went up, is said once.
   * (Leaving the page ends the script: there is nobody left to tell.)
   */
  function reportOrphanedUploads(): void {
    const { paths, skipped, problems } = orphanedUploads;
    const parts = [...problems];
    if (skipped.length > 0) parts.unshift(`未上传: ${joinNamesForToast(skipped)}`);
    if (paths.length > 0) parts.unshift(`已上传，路径未插入终端: ${paths.join(' ')}`);
    if (parts.length > 0) {
      appStore.showToast(`上传期间已离开该终端。${parts.join('；')}`, 12_000);
    }
  }

  /**
   * Uploads files dropped or pasted into the terminal, one after another, then types their
   * server paths at the cursor in one go. Files over the configured limit are skipped.
   */
  async function uploadAndInsertFiles(files: File[]): Promise<void> {
    if (destroyed) {
      orphanedUploads.skipped.push(...files.map(uploadFileName));
      return;
    }
    const limitMb = uploadMaxMb;
    const { accepted, oversized } = splitBySizeLimit(files, limitMb * 1024 * 1024);
    const problems: string[] = [];
    if (oversized.length > 0) {
      problems.push(
        `${joinNamesForToast(oversized.map((f) => f.name))} 超过上传上限 ${limitMb} MB（可在设置中调整）`,
      );
    }

    const paths: string[] = [];
    const failed: string[] = [];
    let failReason = '';
    try {
      for (let i = 0; i < accepted.length && !destroyed; i++) {
        const file = accepted[i];
        const name = uploadFileName(file);
        uploadStatus = describeUploadProgress(name, i, accepted.length, 0, file.size);
        try {
          const res = await uploadFile(file, name, (loaded, total) => {
            uploadStatus = describeUploadProgress(name, i, accepted.length, loaded / total, file.size);
          });
          paths.push(res.path);
        } catch (err) {
          failed.push(name);
          failReason = err instanceof Error ? err.message : String(err);
          if (err instanceof ApiError && err.status === 401) break;
        }
      }
    } finally {
      uploadStatus = null;
    }
    if (failed.length > 0) {
      problems.push(`${joinNamesForToast(failed)} 上传失败: ${failReason}`);
    }
    if (destroyed) {
      const attempted = paths.length + failed.length;
      orphanedUploads.paths.push(...paths);
      orphanedUploads.skipped.push(...accepted.slice(attempted).map(uploadFileName));
      orphanedUploads.problems.push(...problems);
      return;
    }

    const notes: string[] = [];
    if (paths.length > 0) {
      const connected = !!ws && ws.readyState === WebSocket.OPEN;
      sendBinaryText(formatUploadedPathsForTerminal(paths));
      if (!connected) {
        notes.push(`终端未连接，路径未插入: ${paths.join(' ')}`);
      } else if (paths.length === 1) {
        notes.push(`已上传: ${paths[0]}`);
      } else {
        notes.push(`已上传 ${paths.length} 个文件，路径已插入终端`);
      }
    }
    if (notes.length > 0 || problems.length > 0) {
      appStore.showToast([...notes, ...problems].join('；'), problems.length > 0 ? 6000 : 2500);
    }
    maybeAutoFocusTerminal(false);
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
          const name = uploadFileName({ type: payload.type });
          enqueueUploads([new File([payload.blob], name, { type: payload.type })]);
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
    if (payload.kind === 'files') {
      ev.preventDefault();
      ev.stopPropagation();
      enqueueUploads(payload.files);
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

  function clearFileDrag(): void {
    fileDragActive = false;
    if (fileDragWatchdog) {
      clearTimeout(fileDragWatchdog);
      fileDragWatchdog = null;
    }
  }

  // Files dragged from outside the page; in-page tree drags carry no `Files` type and are
  // left alone (App.svelte's window-level guard still blocks stray drops elsewhere).
  function handleFileDragOver(ev: DragEvent): void {
    if (!hasDraggedFiles(ev.dataTransfer?.types)) return;
    ev.preventDefault();
    if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'copy';
    fileDragActive = true;
    // dragover keeps firing while the pointer is over the pane; when it stops without a
    // dragleave (pointer left the window, Esc), hide the hint anyway.
    if (fileDragWatchdog) clearTimeout(fileDragWatchdog);
    fileDragWatchdog = setTimeout(clearFileDrag, 400);
  }

  function handleFileDragLeave(ev: DragEvent): void {
    const next = ev.relatedTarget as Node | null;
    if (next && outerEl?.contains(next)) return;
    clearFileDrag();
  }

  function handleFileDrop(ev: DragEvent): void {
    if (!hasDraggedFiles(ev.dataTransfer?.types)) return;
    ev.preventDefault();
    clearFileDrag();
    const { files, directories } = collectDroppedFiles(ev.dataTransfer);
    if (directories.length > 0) {
      appStore.showToast(`暂不支持上传文件夹: ${joinNamesForToast(directories)}`, 4000);
    }
    enqueueUploads(files);
  }

  function stopLivenessTimers(): void {
    if (pingTimer) {
      clearInterval(pingTimer);
      pingTimer = null;
    }
    if (probeTimer) {
      clearTimeout(probeTimer);
      probeTimer = null;
    }
    unansweredPings = 0;
  }

  function suspendWebSocketForAuthLock(): void {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = null;
    }
    waitingForResume = null;
    stopLivenessTimers();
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
    waitingForResume = null;
    stopLivenessTimers();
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
    const url = buildWsUrl(
      paneTmuxSessionId,
      term.cols || 120,
      term.rows || 40,
      undefined,
      currentTmuxCreatedAt(),
    );
    appStore.wsStatus = reconnectAttempt > 0 ? 'reconnecting' : 'connecting';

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
      linkDown = false;
      inputDropped = false;
      waitingForResume = null;
      syncCoalescer?.reset();
      appStore.wsStatus = 'connected';
      fitAndResize();
      flushEarlyInput();
      // "连接中…" stays until tmux paints something (or briefly, for an idle pane).
      if (firstConnecting && !firstOutputTimer) {
        firstOutputTimer = setTimeout(endFirstConnecting, FIRST_OUTPUT_GRACE_MS);
      }
      const explicitIntent = explicitFocusIntent;
      explicitFocusIntent = false;
      maybeAutoFocusTerminal(explicitIntent);

      // R3-H-03: a half-open connection (sleep, roaming, a proxy dropping it quietly) never
      // fires onclose; pings that get no frame back at all mark the socket dead.
      stopLivenessTimers();
      pingTimer = setInterval(() => {
        if (ws !== socket || socket.readyState !== WebSocket.OPEN) return;
        if (unansweredPings >= WS_MAX_UNANSWERED_PINGS) {
          dropDeadSocket(socket);
          return;
        }
        unansweredPings += 1;
        socket.send(JSON.stringify({ type: 'ping' }));
      }, WS_PING_INTERVAL_MS);
    };

    socket.onmessage = (ev: MessageEvent) => {
      if (destroyed || ws !== socket || !term) return;
      // Any frame (output or pong) proves the connection is alive.
      unansweredPings = 0;
      if (probeTimer) {
        clearTimeout(probeTimer);
        probeTimer = null;
      }
      if (ev.data instanceof ArrayBuffer) {
        if (firstConnecting) endFirstConnecting();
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
            stopLivenessTimers();
            linkDown = false;
            inputDropped = false;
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
      handleSocketGone();
    };
  }

  /** Socket closed (or declared dead): flush, then reconnect unless the session is over. */
  function handleSocketGone(): void {
    syncCoalescer?.flush();
    stopLivenessTimers();
    ws = null;
    discardEarlyInput();
    endFirstConnecting();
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
    linkDown = true;
    appStore.wsStatus = 'reconnecting';
    scheduleReconnect();
  }

  /**
   * R3-L-18: 1 s, 2 s, 4 s ... 30 s with jitter (was: up to 8 s forever, ~450 handshakes per
   * hour offline). Nothing is retried while the browser is offline or the page is hidden:
   * `online` / becoming visible reconnects at once (resumeConnection).
   */
  function scheduleReconnect(): void {
    if (reconnectTimer) clearTimeout(reconnectTimer);
    reconnectTimer = null;
    const parkReason = isBrowserOffline() ? 'offline' : isPageHidden() ? 'hidden' : null;
    if (parkReason) {
      waitingForResume = parkReason;
      return;
    }
    waitingForResume = null;
    const delay = reconnectDelayMs(reconnectAttempt);
    reconnectAttempt += 1;
    reconnectTimer = setTimeout(() => {
      reconnectTimer = null;
      if (
        destroyed ||
        !appStore.authAuthenticated ||
        !shouldScheduleAutoReconnect(destroyed, closedKind)
      ) {
        return;
      }
      if (isBrowserOffline() || isPageHidden()) {
        scheduleReconnect();
        return;
      }
      connectWebSocket();
    }, delay);
  }

  /** R3-H-03: declares a socket that stopped answering dead and reconnects right away. */
  function dropDeadSocket(socket: WebSocket): void {
    if (destroyed || ws !== socket) return;
    handleSocketGone();
    try {
      socket.close();
    } catch {
      // ignore
    }
  }

  /**
   * R3-H-03 / R3-L-18: the network came back or the page is visible again. A parked or
   * backing-off reconnect runs now; an open socket must answer a ping within
   * WS_PROBE_TIMEOUT_MS or it is replaced (it may be half-open after sleep or roaming).
   */
  function resumeConnection(): void {
    if (destroyed || !mounted || !term || !appStore.authAuthenticated) return;
    if (isBrowserOffline() || isPageHidden()) return;
    if (!shouldScheduleAutoReconnect(destroyed, closedKind)) return;
    if (ws && ws.readyState === WebSocket.OPEN) {
      if (probeTimer) return;
      const socket = ws;
      socket.send(JSON.stringify({ type: 'ping' }));
      probeTimer = setTimeout(() => {
        probeTimer = null;
        dropDeadSocket(socket);
      }, WS_PROBE_TIMEOUT_MS);
      return;
    }
    if (ws) return; // still connecting
    if (reconnectTimer || waitingForResume) {
      if (reconnectTimer) clearTimeout(reconnectTimer);
      reconnectTimer = null;
      waitingForResume = null;
      // The next failure starts the backoff at 1 s again.
      reconnectAttempt = 0;
      connectWebSocket();
      if (ws) appStore.wsStatus = 'reconnecting';
    }
  }

  function handleResumeEvent(): void {
    if (typeof document !== 'undefined' && document.hidden) return;
    resumeConnection();
    if (webglRebuildWhenVisible && term && !destroyed) {
      webglRebuildWhenVisible = false;
      loadWebglRenderer(term);
    }
  }

  function loadWebglRenderer(terminal: Terminal): void {
    if (destroyed || webglAddon) return;
    try {
      const webgl = new WebglAddon();
      webgl.onContextLoss(() => {
        // The addon already waited for the browser to restore the context.
        try {
          webgl.dispose();
        } catch {
          // ignore
        }
        if (webglAddon === webgl) webglAddon = null;
        scheduleWebglRebuild(terminal);
      });
      terminal.loadAddon(webgl);
      webglAddon = webgl;
    } catch {
      // Graceful fallback to default canvas/DOM renderer
      webglAddon = null;
    }
  }

  /** R3-L-19: rebuilds the WebGL renderer after a context loss, with a growing delay. */
  function scheduleWebglRebuild(terminal: Terminal): void {
    if (destroyed || webglRebuildTimer || webglRebuilds >= WEBGL_MAX_REBUILDS) return;
    const delay = webglRebuildDelayMs(webglRebuilds);
    webglRebuilds += 1;
    webglRebuildTimer = setTimeout(() => {
      webglRebuildTimer = null;
      if (destroyed || term !== terminal) return;
      if (isPageHidden()) {
        // A hidden page cannot render anyway; rebuild when it is shown again.
        webglRebuildWhenVisible = true;
        return;
      }
      loadWebglRenderer(terminal);
    }, delay);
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

    loadWebglRenderer(terminal);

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
      if (!data) return;
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) {
        bytes[i] = data.charCodeAt(i) & 0xff;
      }
      sendBinaryBytes(bytes);
    });

    containerEl.addEventListener('paste', handlePasteEvent, true);
    outerEl?.addEventListener('dragenter', handleFileDragOver);
    outerEl?.addEventListener('dragover', handleFileDragOver);
    outerEl?.addEventListener('dragleave', handleFileDragLeave);
    outerEl?.addEventListener('drop', handleFileDrop);

    fit.fit();
    resizeObserver = new ResizeObserver(() => {
      scheduleResize();
    });
    resizeObserver.observe(containerEl);

    window.addEventListener('online', handleResumeEvent);
    document.addEventListener('visibilitychange', handleResumeEvent);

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
      waitingForResume = null;
      stopLivenessTimers();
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
    if (firstOutputTimer) clearTimeout(firstOutputTimer);
    pendingInput = [];
    stopLivenessTimers();
    window.removeEventListener('online', handleResumeEvent);
    document.removeEventListener('visibilitychange', handleResumeEvent);
    resizeObserver?.disconnect();
    containerEl?.removeEventListener('paste', handlePasteEvent, true);
    outerEl?.removeEventListener('dragenter', handleFileDragOver);
    outerEl?.removeEventListener('dragover', handleFileDragOver);
    outerEl?.removeEventListener('dragleave', handleFileDragLeave);
    outerEl?.removeEventListener('drop', handleFileDrop);
    clearFileDrag();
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
    if (webglRebuildTimer) {
      clearTimeout(webglRebuildTimer);
      webglRebuildTimer = null;
    }
    // R3-L-19: free the GPU context now; disposing the addon alone leaves it to the GC.
    if (webglAddon) {
      releaseWebglContexts(containerEl);
    }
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

<div
  class="terminal-outer"
  bind:this={outerEl}
  style="--term-bg: {activeTheme.background || '#faf9de'}"
>
  <div
    class="terminal-container"
    bind:this={containerEl}
    onclick={() => term?.focus()}
    role="presentation"
  ></div>

  {#if firstConnecting && closedKind === 'none' && !linkDown}
    <div class="terminal-connecting" role="status" aria-live="polite" data-testid="terminal-connecting">
      <span class="connecting-dot"></span>
      <span>连接中…</span>
    </div>
  {/if}

  {#if closedKind === 'none' && (linkDown || inputDropped)}
    <div class="terminal-status-banner link-down" role="status" aria-live="polite" data-testid="terminal-link-down">
      <div class="status-copy">
        <span class="status-dot"></span>
        <span>
          连接已中断，输入不会发送 ·
          {waitingForResume === 'offline'
            ? '网络恢复后自动重连'
            : waitingForResume === 'hidden'
              ? '回到页面后自动重连'
              : '正在重连…'}
        </span>
      </div>
      <button type="button" class="reconnect-btn" onclick={handleManualReconnect}>
        立即重连
      </button>
    </div>
  {:else if closedKind === 'detached'}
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

  {#if fileDragActive}
    <div class="file-drop-overlay" aria-hidden="true">
      <div class="file-drop-card">
        <span class="file-drop-title">松开以上传到服务器</span>
        <span class="file-drop-sub">路径会插入到光标处 · 单个文件上限 {uploadMaxMb} MB</span>
      </div>
    </div>
  {/if}

  {#if uploadStatus}
    <div class="upload-banner" role="status" aria-live="polite">{uploadStatus}</div>
  {/if}
</div>

{#if showKeyBar}
  <!-- R3-M-12: right above the soft keyboard (or the bottom edge), where the thumbs are. -->
  <div class="term-keybar" role="toolbar" aria-label="终端按键" data-testid="terminal-keybar">
    {#each KEY_BAR_BUTTONS as key (key.id)}
      <button
        type="button"
        class="keybar-btn"
        class:danger={key.id === 'ctrl-c'}
        tabindex="-1"
        title={key.title}
        aria-label={key.title}
        data-key={key.id}
        onpointerdown={keepFocus}
        onmousedown={keepFocus}
        onclick={() => sendKeyBarKey(key.id)}
      >
        {key.label}
      </button>
    {/each}
  </div>
{/if}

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

  .terminal-connecting {
    position: absolute;
    top: 14px;
    left: 50%;
    transform: translateX(-50%);
    display: inline-flex;
    align-items: center;
    gap: 8px;
    padding: 5px 12px;
    border-radius: 999px;
    font-size: 12px;
    color: var(--ink-secondary);
    background: var(--surface-elevated);
    border: 1px solid var(--border-hairline);
    box-shadow: var(--shadow-popover);
    pointer-events: none;
    z-index: 24;
  }

  .connecting-dot {
    width: 7px;
    height: 7px;
    border-radius: 50%;
    background: var(--accent);
    opacity: 0.8;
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

  .terminal-status-banner.link-down {
    border-color: var(--signal-waiting-border);
  }

  .terminal-status-banner.link-down .status-dot {
    background: var(--signal-waiting);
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

  .file-drop-overlay {
    position: absolute;
    inset: 6px;
    display: flex;
    align-items: center;
    justify-content: center;
    border: 2px dashed var(--accent);
    border-radius: var(--radius-md);
    background: color-mix(in srgb, var(--surface-elevated) 72%, transparent);
    pointer-events: none;
    z-index: 30;
  }

  .file-drop-card {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 4px;
    padding: 14px 20px;
    border-radius: var(--radius-md);
    background: var(--surface-elevated);
    border: 1px solid var(--accent-border);
    box-shadow: var(--shadow-popover);
    color: var(--ink-primary);
  }

  .file-drop-title {
    font-size: 14px;
    font-weight: 600;
  }

  .file-drop-sub {
    font-size: 12px;
    color: var(--ink-secondary);
  }

  .term-keybar {
    flex-shrink: 0;
    display: flex;
    gap: 6px;
    padding: 6px max(8px, env(safe-area-inset-right, 0px)) 6px max(8px, env(safe-area-inset-left, 0px));
    background: var(--surface-panel);
    border-top: 1px solid var(--border-hairline);
    overflow-x: auto;
    scrollbar-width: none;
    -webkit-user-select: none;
    user-select: none;
    -webkit-touch-callout: none;
  }

  .term-keybar::-webkit-scrollbar {
    display: none;
  }

  .keybar-btn {
    flex: 1 0 auto;
    min-width: 44px;
    height: 36px;
    padding: 0 10px;
    border: 1px solid var(--border-strong);
    border-radius: var(--radius-sm);
    background: var(--surface-inset);
    color: var(--ink-primary);
    font-family: var(--font-mono);
    font-size: 14px;
    font-weight: 600;
    cursor: pointer;
    touch-action: manipulation;
  }

  .keybar-btn:active {
    background: var(--accent-soft);
    border-color: var(--accent-border);
  }

  .keybar-btn.danger {
    color: var(--signal-danger);
  }

  .upload-banner {
    position: absolute;
    right: 16px;
    bottom: 16px;
    max-width: calc(100% - 32px);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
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
