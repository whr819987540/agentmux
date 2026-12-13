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

  if (!focusKey && url.hash) {
    focusKey = parseFocusFromHash(url.hash);
  }

  return {
    urlToken,
    focusKey,
    sanitizedHref: changed ? url.toString() : null,
  };
}
