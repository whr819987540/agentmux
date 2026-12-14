import { describe, expect, it } from 'vitest';
import {
  extractAuthUrlParams,
  hrefWithoutFocusHash,
  parseFocusFromHash,
  resolveStartupTokenCandidates,
  safeDecodeURIComponent,
} from './authGate';

describe('authGate URL & hash parsing helpers (M-10)', () => {
  it('safely decodes valid URI components and returns empty string on malformed percent sequences', () => {
    expect(safeDecodeURIComponent('')).toBe('');
    expect(safeDecodeURIComponent('av%3Aantigravity-cli%3Aabc-123')).toBe(
      'av:antigravity-cli:abc-123',
    );
    expect(safeDecodeURIComponent('%E4%B8%AD%E6%96%87')).toBe('中文');
    // Malformed percent encoding must never throw URIError
    expect(() => safeDecodeURIComponent('%zz')).not.toThrow();
    expect(safeDecodeURIComponent('%zz')).toBe('');
    expect(safeDecodeURIComponent('prefix%E4%B8')).toBe('');
  });

  it('parses #focus= hashes safely and ignores malformed or unrelated hashes', () => {
    expect(parseFocusFromHash('#focus=tmux%3A%2410%3A100')).toBe('tmux:$10:100');
    expect(parseFocusFromHash('focus=av%3Aantigravity-cli%3A123')).toBe(
      'av:antigravity-cli:123',
    );
    expect(() => parseFocusFromHash('#focus=%zz')).not.toThrow();
    expect(parseFocusFromHash('#focus=%zz')).toBe('');
    expect(parseFocusFromHash('#other=123')).toBe('');
    expect(parseFocusFromHash('')).toBe('');
  });

  it('extracts token and focus params, strips sensitive query params, and survives malformed #focus=%zz', () => {
    const withQuery = extractAuthUrlParams(
      'https://av.whrpc/term/?token=my-secret&focus=av%3Ac1&keep=1#section',
    );
    expect(withQuery.urlToken).toBe('my-secret');
    expect(withQuery.focusKey).toBe('av:c1');
    expect(withQuery.sanitizedHref).toBe('https://av.whrpc/term/?keep=1#section');

    // R2-L-23: a consumed #focus= hash is stripped so reloads do not jump again
    const withHashFocus = extractAuthUrlParams('https://av.whrpc/term/#focus=tmux%3A%245%3A100');
    expect(withHashFocus.urlToken).toBe('');
    expect(withHashFocus.focusKey).toBe('tmux:$5:100');
    expect(withHashFocus.sanitizedHref).toBe('https://av.whrpc/term/');

    const withMalformedHash = extractAuthUrlParams('https://av.whrpc/term/#focus=%zz');
    expect(withMalformedHash.urlToken).toBe('');
    expect(withMalformedHash.focusKey).toBe('');
    expect(withMalformedHash.sanitizedHref).toBe('https://av.whrpc/term/');

    const queryAndHashFocus = extractAuthUrlParams(
      'https://av.whrpc/term/?focus=av%3Aq&keep=1#focus=av%3Ah',
    );
    expect(queryAndHashFocus.focusKey).toBe('av:q');
    expect(queryAndHashFocus.sanitizedHref).toBe('https://av.whrpc/term/?keep=1');

    const unrelated = extractAuthUrlParams('https://av.whrpc/term/#section');
    expect(unrelated.sanitizedHref).toBeNull();

    const invalidHref = extractAuthUrlParams('not-a-valid-url');
    expect(invalidHref).toEqual({ urlToken: '', focusKey: '', sanitizedHref: null });
  });

  it('R2-L-23: hrefWithoutFocusHash strips only #focus= fragments', () => {
    expect(hrefWithoutFocusHash('https://av.whrpc/term/?a=1#focus=av%3Ax')).toBe(
      'https://av.whrpc/term/?a=1',
    );
    expect(hrefWithoutFocusHash('https://av.whrpc/term/#section')).toBeNull();
    expect(hrefWithoutFocusHash('https://av.whrpc/term/')).toBeNull();
    expect(hrefWithoutFocusHash('not a url')).toBeNull();
  });

  it('R2-L-26 / R2-M-02: orders URL, desktop, then legacy stored tokens and skips duplicates / blanks', () => {
    expect(
      resolveStartupTokenCandidates({ url: ' url-tok ', desktop: 'desk-tok', stored: 'stored-tok' }),
    ).toEqual([
      { source: 'url', token: 'url-tok' },
      { source: 'desktop', token: 'desk-tok' },
      { source: 'stored', token: 'stored-tok' },
    ]);
    expect(resolveStartupTokenCandidates({ url: 'same', desktop: ' same ', stored: 'same' })).toEqual([
      { source: 'url', token: 'same' },
    ]);
    expect(resolveStartupTokenCandidates({ desktop: 'tok', stored: ' tok ' })).toEqual([
      { source: 'desktop', token: 'tok' },
    ]);
    expect(resolveStartupTokenCandidates({ url: '', stored: 'stored-tok' })).toEqual([
      { source: 'stored', token: 'stored-tok' },
    ]);
    expect(resolveStartupTokenCandidates({ url: '  ', desktop: null, stored: undefined })).toEqual([]);
  });
});
