/**
 * R3-L-19: WebGL context lifecycle for the terminal renderer.
 *
 * Browsers cap live WebGL contexts (about 16 per page in Chromium). Disposing xterm's WebGL
 * addon detaches its canvas but leaves the context alive until garbage collection, so quick
 * session switches pile contexts up until the browser drops the oldest one, which is often
 * the visible terminal's.
 */

/** Rebuild attempts after the browser dropped the renderer's context, per terminal pane. */
export const WEBGL_MAX_REBUILDS = 3;
/** First rebuild delay; doubles per attempt (the addon already waited 3 s for a restore). */
export const WEBGL_REBUILD_BASE_MS = 1000;

export function webglRebuildDelayMs(attempt: number): number {
  return WEBGL_REBUILD_BASE_MS * 2 ** Math.max(0, Math.floor(attempt));
}

/**
 * Releases the WebGL contexts of the canvases under `root` right away. Call it before the
 * addon is disposed (which removes the canvas). Returns how many contexts were released.
 */
export function releaseWebglContexts(root: ParentNode | null | undefined): number {
  if (!root) return 0;
  let released = 0;
  for (const canvas of Array.from(root.querySelectorAll('canvas'))) {
    let gl: WebGL2RenderingContext | null = null;
    try {
      // Returns the canvas's existing WebGL2 context; null for a 2D canvas.
      gl = canvas.getContext('webgl2') as WebGL2RenderingContext | null;
    } catch {
      gl = null;
    }
    if (!gl || (typeof gl.isContextLost === 'function' && gl.isContextLost())) continue;
    const ext = gl.getExtension('WEBGL_lose_context');
    if (ext) {
      ext.loseContext();
      released += 1;
    }
  }
  return released;
}
