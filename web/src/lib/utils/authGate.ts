export interface ExtractedUrlParams {
  urlToken: string;
  focusKey: string;
  sanitizedHref: string | null;
}

/**
 * Safely decodes a URI component without throwing URIError on malformed
 * percent-encoding sequences such as `%zz` or truncated `%E4%B8`.
 */
export function safeDecodeURIComponent(value: string): string {
  if (!value) return '';
  try {
    return decodeURIComponent(value);
  } catch {
    return '';
  }
}

/**
 * Extracts a focus target key from a location hash like `#focus=...`.
 * Returns `''` on missing prefix or malformed percent-encoding.
 */
export function parseFocusFromHash(rawHash: string): string {
  if (!rawHash) return '';
  const hash = rawHash.replace(/^#/, '');
  if (!hash.startsWith('focus=')) {
    return '';
  }
  return safeDecodeURIComponent(hash.slice('focus='.length)).trim();
}

/**
 * Extracts optional `?token=` and `?focus=` / `#focus=` parameters from a URL,
 * returning a sanitized href with `token` and `focus` query params stripped
 * whenever either was present.
 */
export function extractAuthUrlParams(href: string): ExtractedUrlParams {
  let url: URL;
  try {
    url = new URL(href);
  } catch {
    return { urlToken: '', focusKey: '', sanitizedHref: null };
  }

  const urlToken = url.searchParams.get('token') ?? '';
  let focusKey = url.searchParams.get('focus') ?? '';

  let changed = false;
  if (url.searchParams.has('token')) {
    url.searchParams.delete('token');
    changed = true;
  }
  if (url.searchParams.has('focus')) {
    url.searchParams.delete('focus');
    changed = true;
  }

  // R2-L-23: a `#focus=` hash is consumed here, so strip it as well; otherwise every
  // reload would jump back to that (possibly long gone) target.
  if (isFocusHash(url.hash)) {
    if (!focusKey) {
      focusKey = parseFocusFromHash(url.hash);
    }
    url.hash = '';
    changed = true;
  }

  return {
    urlToken,
    focusKey,
    sanitizedHref: changed ? url.toString() : null,
  };
}

function isFocusHash(rawHash: string): boolean {
  return Boolean(rawHash) && rawHash.replace(/^#/, '').startsWith('focus=');
}

/**
 * R2-L-23: Returns `href` without its `#focus=...` fragment, or null when the URL has
 * no focus hash (nothing to clean up) or cannot be parsed.
 */
export function hrefWithoutFocusHash(href: string): string | null {
  let url: URL;
  try {
    url = new URL(href);
  } catch {
    return null;
  }
  if (!isFocusHash(url.hash)) return null;
  url.hash = '';
  return url.toString();
}

export interface StartupTokenCandidate {
  /**
   * `url`: `?token=` in the page URL; `desktop`: handed over by the desktop client's init script;
   * `stored`: left in localStorage by an older web UI or desktop build (R2-M-02 migration).
   */
  source: 'url' | 'desktop' | 'stored';
  token: string;
}

/**
 * R2-L-26 / R2-M-02: Tokens to try at startup when the browser holds no valid session cookie,
 * in order: the `?token=` from the URL, the desktop client's token, then a legacy stored one.
 * Blank and duplicate tokens are skipped. Each is exchanged for the session cookie; none is
 * ever persisted by the web UI.
 */
export function resolveStartupTokenCandidates(sources: {
  url?: string | null;
  desktop?: string | null;
  stored?: string | null;
}): StartupTokenCandidate[] {
  const out: StartupTokenCandidate[] = [];
  const seen = new Set<string>();
  const add = (source: StartupTokenCandidate['source'], raw: string | null | undefined) => {
    const token = (raw ?? '').trim();
    if (!token || seen.has(token)) return;
    seen.add(token);
    out.push({ source, token });
  };
  add('url', sources.url);
  add('desktop', sources.desktop);
  add('stored', sources.stored);
  return out;
}
