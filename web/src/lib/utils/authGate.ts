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
  source: 'url' | 'stored';
  token: string;
}

/**
 * R2-L-26: Tokens to verify at startup, in order: the `?token=` from the URL, then the
 * locally stored one (skipped when identical). Callers persist a token only after it
 * passed verification.
 */
export function resolveStartupTokenCandidates(
  urlToken: string | null | undefined,
  storedToken: string | null | undefined,
): StartupTokenCandidate[] {
  const out: StartupTokenCandidate[] = [];
  const fromUrl = (urlToken ?? '').trim();
  const stored = (storedToken ?? '').trim();
  if (fromUrl) out.push({ source: 'url', token: fromUrl });
  if (stored && stored !== fromUrl) out.push({ source: 'stored', token: stored });
  return out;
}
