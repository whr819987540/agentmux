import { Marked, type Token, type TokenizerExtension, type Tokens } from 'marked';

/**
 * Safe, AST-only Markdown parser for read-only session transcripts, aligned with
 * AgentsView's formatting rules (GFM + breaks, Claude Code `<bash-input>` /
 * `<bash-stdout>` / `<bash-stderr>` wrappers, literal unknown XML blocks).
 *
 * Security invariant: output is a typed AST rendered strictly through Svelte
 * templates (never `{@html}`). Raw HTML tags stay literal text, links only
 * permit http(s)/mailto schemes, and images never trigger automatic network
 * fetches.
 */

export type MdAlign = 'left' | 'center' | 'right' | null;

export type MdCodeVariant = 'bash-input' | 'bash-stdout' | 'bash-stderr';

export type MdInline =
  | { type: 'text'; text: string }
  | { type: 'strong'; children: MdInline[] }
  | { type: 'em'; children: MdInline[] }
  | { type: 'del'; children: MdInline[] }
  | { type: 'codespan'; text: string }
  | { type: 'br' }
  | { type: 'link'; href: string; title?: string; children: MdInline[] }
  | { type: 'image'; alt: string; href?: string; isAsset?: boolean };

export interface MdListItem {
  task: boolean;
  checked: boolean;
  loose: boolean;
  blocks: MdBlock[];
}

export interface MdTableCell {
  align: MdAlign;
  inlines: MdInline[];
}

export type MdBlock =
  | { type: 'paragraph'; inlines: MdInline[] }
  | { type: 'heading'; depth: 1 | 2 | 3 | 4 | 5 | 6; inlines: MdInline[] }
  | { type: 'code'; text: string; lang: string; variant?: MdCodeVariant }
  | { type: 'xml_block'; text: string }
  | { type: 'blockquote'; blocks: MdBlock[] }
  | { type: 'list'; ordered: boolean; start: number; loose: boolean; items: MdListItem[] }
  | { type: 'table'; header: MdTableCell[]; rows: MdTableCell[][] }
  | { type: 'hr' };

const MAX_AST_DEPTH = 24;

/** Standard HTML tags (lowercase) — matches AgentsView's KNOWN_HTML_TAGS. */
const KNOWN_HTML_TAGS = new Set([
  'a', 'abbr', 'address', 'area', 'article', 'aside', 'audio', 'b', 'base', 'bdi', 'bdo',
  'blockquote', 'body', 'br', 'button', 'canvas', 'caption', 'cite', 'code', 'col', 'colgroup',
  'data', 'datalist', 'dd', 'del', 'details', 'dfn', 'dialog', 'div', 'dl', 'dt', 'em', 'embed',
  'fieldset', 'figcaption', 'figure', 'footer', 'form', 'h1', 'h2', 'h3', 'h4', 'h5', 'h6', 'head',
  'header', 'hgroup', 'hr', 'html', 'i', 'iframe', 'img', 'input', 'ins', 'kbd', 'label', 'legend',
  'li', 'link', 'main', 'map', 'mark', 'menu', 'meta', 'meter', 'nav', 'noscript', 'object', 'ol',
  'optgroup', 'option', 'output', 'p', 'picture', 'pre', 'progress', 'q', 'rp', 'rt', 'ruby', 's',
  'samp', 'script', 'section', 'select', 'slot', 'small', 'source', 'span', 'strong', 'style',
  'sub', 'summary', 'sup', 'svg', 'table', 'tbody', 'td', 'template', 'textarea', 'tfoot', 'th',
  'thead', 'time', 'title', 'tr', 'track', 'u', 'ul', 'var', 'video', 'wbr',
]);

const BASH_WRAPPER_TAGS = new Set(['bash-input', 'bash-stdout', 'bash-stderr']);

const SAFE_BR_TAG_RE = /^<br\s*\/?>$/i;
const OPENING_XML_TAG_RE = /^ {0,3}<([A-Za-z][A-Za-z0-9:_-]*)(?:\s+(?:"[^"]*"|'[^']*'|[^"'<>])*)?>/;
const ASSET_SCHEME = 'asset://';

interface BashCodeToken {
  type: 'bashCode';
  raw: string;
  lang: string;
  text: string;
  variant: MdCodeVariant;
}

interface UnknownXmlBlockToken {
  type: 'unknownXmlBlock';
  raw: string;
  text: string;
}

/**
 * Consumes Claude Code's `<bash-input>` / `<bash-stdout>` / `<bash-stderr>`
 * wrapper tags at the block lexer level (never inside Markdown code blocks).
 */
function bashWrapperExtension(
  name: string,
  tag: string,
  prefix: string,
  lang: string,
  variant: MdCodeVariant,
): TokenizerExtension {
  const startRe = new RegExp(`^ {0,3}<${tag}>`, 'gm');
  const fullRe = new RegExp(`^ {0,3}<${tag}>([\\s\\S]*?)</${tag}>[ \\t]*(?:\\r?\\n|$)`);
  return {
    name,
    level: 'block',
    start(src: string) {
      startRe.lastIndex = 0;
      let m: RegExpExecArray | null;
      while ((m = startRe.exec(src)) !== null) {
        if (fullRe.test(src.slice(m.index))) return m.index;
      }
      return undefined;
    },
    tokenizer(src: string) {
      const m = fullRe.exec(src);
      if (!m) return undefined;
      const captured = m[1] ?? '';
      if (!captured.trim()) {
        return { type: 'space', raw: m[0] };
      }
      const trimmed = captured.replace(/^\r?\n/, '').replace(/\r?\n$/, '');
      return {
        type: 'bashCode',
        raw: m[0],
        lang,
        text: prefix + trimmed,
        variant,
      } satisfies BashCodeToken;
    },
  };
}

/**
 * Matches a standalone balanced unknown XML block (e.g. `<system-reminder>…</system-reminder>`)
 * at the start of a block, skipping fenced code blocks inside it so nested fences do not confuse
 * tag balancing. Returns the exclusive end index in `src`, or -1 when not a standalone block.
 */
function findBalancedUnknownXmlEnd(src: string): number {
  const open = OPENING_XML_TAG_RE.exec(src);
  if (!open) return -1;
  const tagText = open[0];
  if (/\/\s*>$/.test(tagText)) return -1;
  const tagName = open[1].toLowerCase();
  if (KNOWN_HTML_TAGS.has(tagName) || BASH_WRAPPER_TAGS.has(tagName)) return -1;

  // Match same-name open/close tags linearly while ignoring fenced code blocks.
  const openTagRe = new RegExp(`<${escapeRegExp(open[1])}(?=[\\s>])(?:"[^"]*"|'[^']*'|[^"'<>])*>`, 'gi');
  const closeTagRe = new RegExp(`</${escapeRegExp(open[1])}\\s*>`, 'gi');

  let depth = 1;
  let pos = tagText.length;
  let inFence = false;
  let fenceChar = '';
  let fenceLen = 0;

  while (pos < src.length) {
    const atLineStart = pos === 0 || src[pos - 1] === '\n';
    if (atLineStart) {
      const lineEndIdx = src.indexOf('\n', pos);
      const lineEnd = lineEndIdx === -1 ? src.length : lineEndIdx;
      const line = src.slice(pos, lineEnd);
      const fence = /^ {0,3}(`{3,}|~{3,})/.exec(line);
      if (fence) {
        const marker = fence[1];
        if (!inFence) {
          inFence = true;
          fenceChar = marker[0];
          fenceLen = marker.length;
          pos = lineEndIdx === -1 ? src.length : lineEndIdx + 1;
          continue;
        }
        if (
          marker[0] === fenceChar &&
          marker.length >= fenceLen &&
          line.trim().replace(new RegExp(escapeRegExp(fenceChar), 'g'), '') === ''
        ) {
          inFence = false;
          pos = lineEndIdx === -1 ? src.length : lineEndIdx + 1;
          continue;
        }
      }
      if (inFence) {
        pos = lineEndIdx === -1 ? src.length : lineEndIdx + 1;
        continue;
      }
    }

    const nextLt = src.indexOf('<', pos);
    if (nextLt === -1) return -1;
    // Check if we jumped across a newline into a fence start.
    const nextNl = src.indexOf('\n', pos);
    if (nextNl !== -1 && nextNl < nextLt) {
      pos = nextNl + 1;
      continue;
    }

    if (src[nextLt + 1] === '/') {
      closeTagRe.lastIndex = nextLt;
      const cm = closeTagRe.exec(src);
      if (cm && cm.index === nextLt) {
        depth -= 1;
        pos = nextLt + cm[0].length;
        if (depth === 0) {
          // Only treat as a block when the closing tag finishes the line.
          const restEnd = src.indexOf('\n', pos);
          const tail = src.slice(pos, restEnd === -1 ? src.length : restEnd);
          if (tail.trim() !== '') return -1;
          return restEnd === -1 ? src.length : restEnd + 1;
        }
        continue;
      }
    } else {
      openTagRe.lastIndex = nextLt;
      const om = openTagRe.exec(src);
      if (om && om.index === nextLt && !/\/\s*>$/.test(om[0])) {
        depth += 1;
        pos = nextLt + om[0].length;
        continue;
      }
    }
    pos = nextLt + 1;
  }
  return -1;
}

function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

function unknownXmlBlockExtension(): TokenizerExtension {
  const startRe = /^ {0,3}<([A-Za-z][A-Za-z0-9:_-]*)(?:[\s>])/gm;
  return {
    name: 'unknownXmlBlock',
    level: 'block',
    start(src: string) {
      startRe.lastIndex = 0;
      let m: RegExpExecArray | null;
      while ((m = startRe.exec(src)) !== null) {
        const tag = m[1].toLowerCase();
        if (KNOWN_HTML_TAGS.has(tag) || BASH_WRAPPER_TAGS.has(tag)) continue;
        if (findBalancedUnknownXmlEnd(src.slice(m.index)) > 0) return m.index;
      }
      return undefined;
    },
    tokenizer(src: string) {
      const end = findBalancedUnknownXmlEnd(src);
      if (end < 0) return undefined;
      const raw = src.slice(0, end);
      return {
        type: 'unknownXmlBlock',
        raw,
        text: raw.replace(/\r?\n$/, ''),
      } satisfies UnknownXmlBlockToken;
    },
  };
}

const markedInstance = new Marked({
  gfm: true,
  breaks: true,
});

markedInstance.use({
  extensions: [
    bashWrapperExtension('bashInput', 'bash-input', '!', 'shell', 'bash-input'),
    bashWrapperExtension('bashStdout', 'bash-stdout', '', '', 'bash-stdout'),
    bashWrapperExtension('bashStderr', 'bash-stderr', '', '', 'bash-stderr'),
    unknownXmlBlockExtension(),
  ],
});

/**
 * Validates an external Markdown URL. Only absolute `http:`, `https:`, and
 * `mailto:` URLs are allowed; relative paths, protocol-relative URLs,
 * `javascript:`, `data:`, `file:`, etc. are rejected.
 */
export function safeMarkdownHref(raw: string | null | undefined): string | null {
  if (!raw) return null;
  // Strip ASCII control characters & outer whitespace that browsers may ignore.
  const cleaned = raw.replace(/[\u0000-\u001f\u007f]/g, '').trim();
  if (!cleaned) return null;
  try {
    const parsed = new URL(cleaned);
    if (
      parsed.protocol === 'http:' ||
      parsed.protocol === 'https:' ||
      parsed.protocol === 'mailto:'
    ) {
      return parsed.href;
    }
    return null;
  } catch {
    return null;
  }
}

function extractAssetLabel(rawHref: string, alt: string): string {
  if (alt.trim()) return alt.trim();
  const tail = rawHref.slice(ASSET_SCHEME.length).replace(/^\/+/, '');
  const seg = tail.split('/').pop() || tail;
  return seg || '图片';
}

function pushText(out: MdInline[], text: string): void {
  if (!text) return;
  const prev = out[out.length - 1];
  if (prev && prev.type === 'text') {
    prev.text += text;
  } else {
    out.push({ type: 'text', text });
  }
}

function convertInlines(tokens: Token[] | undefined, depth: number): MdInline[] {
  if (!tokens || tokens.length === 0) return [];
  const out: MdInline[] = [];

  for (const rawTok of tokens) {
    if (depth >= MAX_AST_DEPTH) {
      pushText(out, rawTok.raw ?? '');
      continue;
    }

    switch (rawTok.type) {
      case 'checkbox':
        // Rendered via list item `task`/`checked` metadata instead of inline token.
        break;

      case 'text': {
        const tok = rawTok as Tokens.Text;
        if (tok.tokens && tok.tokens.length > 0) {
          for (const child of convertInlines(tok.tokens, depth + 1)) {
            if (child.type === 'text') pushText(out, child.text);
            else out.push(child);
          }
        } else {
          pushText(out, tok.text);
        }
        break;
      }

      case 'escape': {
        const tok = rawTok as Tokens.Escape;
        pushText(out, tok.text);
        break;
      }

      case 'codespan': {
        const tok = rawTok as Tokens.Codespan;
        out.push({ type: 'codespan', text: tok.text });
        break;
      }

      case 'br':
        out.push({ type: 'br' });
        break;

      case 'strong': {
        const tok = rawTok as Tokens.Strong;
        const children = convertInlines(tok.tokens, depth + 1);
        if (children.length > 0) out.push({ type: 'strong', children });
        break;
      }

      case 'em': {
        const tok = rawTok as Tokens.Em;
        const children = convertInlines(tok.tokens, depth + 1);
        if (children.length > 0) out.push({ type: 'em', children });
        break;
      }

      case 'del': {
        const tok = rawTok as Tokens.Del;
        const children = convertInlines(tok.tokens, depth + 1);
        if (children.length > 0) out.push({ type: 'del', children });
        break;
      }

      case 'link': {
        const tok = rawTok as Tokens.Link;
        const href = safeMarkdownHref(tok.href);
        const children =
          tok.tokens && tok.tokens.length > 0
            ? convertInlines(tok.tokens, depth + 1)
            : [{ type: 'text' as const, text: tok.text || tok.href }];
        if (href) {
          out.push({
            type: 'link',
            href,
            title: tok.title || undefined,
            children,
          });
        } else {
          // Unsafe link scheme: keep visible label as inert plain text.
          for (const child of children) {
            if (child.type === 'text') pushText(out, child.text);
            else out.push(child);
          }
        }
        break;
      }

      case 'image': {
        const tok = rawTok as Tokens.Image;
        const rawHref = (tok.href ?? '').trim();
        if (rawHref.startsWith(ASSET_SCHEME)) {
          out.push({
            type: 'image',
            alt: extractAssetLabel(rawHref, tok.text ?? ''),
            isAsset: true,
          });
        } else {
          const safe = safeMarkdownHref(rawHref);
          const alt = (tok.text ?? '').trim() || safe || rawHref || '图片';
          out.push({
            type: 'image',
            alt,
            href: safe ?? undefined,
          });
        }
        break;
      }

      case 'html': {
        const tok = rawTok as Tokens.HTML;
        if (SAFE_BR_TAG_RE.test(tok.raw.trim())) {
          out.push({ type: 'br' });
        } else {
          pushText(out, tok.raw);
        }
        break;
      }

      default:
        pushText(out, rawTok.raw ?? '');
        break;
    }
  }

  return out;
}

function clampHeadingDepth(d: number): 1 | 2 | 3 | 4 | 5 | 6 {
  if (d <= 1) return 1;
  if (d === 2) return 2;
  if (d === 3) return 3;
  if (d === 4) return 4;
  if (d === 5) return 5;
  return 6;
}

function convertBlocks(tokens: Token[] | undefined, depth: number): MdBlock[] {
  if (!tokens || tokens.length === 0) return [];
  const out: MdBlock[] = [];

  for (const rawTok of tokens) {
    if (rawTok.type === 'space' || rawTok.type === 'def' || rawTok.type === 'checkbox') {
      continue;
    }

    if (depth >= MAX_AST_DEPTH) {
      const rawText = (rawTok.raw ?? '').trim();
      if (rawText) {
        out.push({ type: 'paragraph', inlines: [{ type: 'text', text: rawText }] });
      }
      continue;
    }

    switch (rawTok.type) {
      case 'paragraph': {
        const tok = rawTok as Tokens.Paragraph;
        const inlines = convertInlines(tok.tokens, depth + 1);
        if (inlines.length > 0) out.push({ type: 'paragraph', inlines });
        break;
      }

      case 'text': {
        // Tight list items wrap inline content inside a block-level `text` token.
        const tok = rawTok as Tokens.Text;
        const inlines =
          tok.tokens && tok.tokens.length > 0
            ? convertInlines(tok.tokens, depth + 1)
            : tok.text
              ? [{ type: 'text' as const, text: tok.text }]
              : [];
        if (inlines.length > 0) out.push({ type: 'paragraph', inlines });
        break;
      }

      case 'heading': {
        const tok = rawTok as Tokens.Heading;
        const inlines = convertInlines(tok.tokens, depth + 1);
        if (inlines.length > 0) {
          out.push({
            type: 'heading',
            depth: clampHeadingDepth(tok.depth),
            inlines,
          });
        }
        break;
      }

      case 'code': {
        const tok = rawTok as Tokens.Code;
        out.push({
          type: 'code',
          text: tok.text,
          lang: (tok.lang ?? '').trim().split(/\s+/)[0] ?? '',
        });
        break;
      }

      case 'bashCode': {
        const tok = rawTok as unknown as BashCodeToken;
        out.push({
          type: 'code',
          text: tok.text,
          lang: tok.lang,
          variant: tok.variant,
        });
        break;
      }

      case 'unknownXmlBlock': {
        const tok = rawTok as unknown as UnknownXmlBlockToken;
        if (tok.text.trim()) {
          out.push({ type: 'xml_block', text: tok.text });
        }
        break;
      }

      case 'blockquote': {
        const tok = rawTok as Tokens.Blockquote;
        const blocks = convertBlocks(tok.tokens, depth + 1);
        if (blocks.length > 0) out.push({ type: 'blockquote', blocks });
        break;
      }

      case 'list': {
        const tok = rawTok as Tokens.List;
        const startNum = typeof tok.start === 'number' ? tok.start : Number(tok.start) || 1;
        const items: MdListItem[] = tok.items.map((item) => ({
          task: Boolean(item.task),
          checked: Boolean(item.checked),
          loose: Boolean(item.loose),
          blocks: convertBlocks(item.tokens, depth + 1),
        }));
        if (items.length > 0) {
          out.push({
            type: 'list',
            ordered: Boolean(tok.ordered),
            start: startNum,
            loose: Boolean(tok.loose),
            items,
          });
        }
        break;
      }

      case 'table': {
        const tok = rawTok as Tokens.Table;
        const header: MdTableCell[] = tok.header.map((cell, idx) => ({
          align: tok.align[idx] ?? null,
          inlines: convertInlines(cell.tokens, depth + 1),
        }));
        const rows: MdTableCell[][] = tok.rows.map((row) =>
          row.map((cell, idx) => ({
            align: tok.align[idx] ?? null,
            inlines: convertInlines(cell.tokens, depth + 1),
          })),
        );
        out.push({ type: 'table', header, rows });
        break;
      }

      case 'hr':
        out.push({ type: 'hr' });
        break;

      case 'html': {
        // Untrusted HTML blocks stay literal plain text.
        const tok = rawTok as Tokens.HTML;
        const trimmed = tok.raw.replace(/^\r?\n+|\r?\n+$/g, '');
        if (trimmed) {
          out.push({ type: 'paragraph', inlines: [{ type: 'text', text: trimmed }] });
        }
        break;
      }

      default: {
        const fallback = (rawTok.raw ?? '').trim();
        if (fallback) {
          out.push({ type: 'paragraph', inlines: [{ type: 'text', text: fallback }] });
        }
        break;
      }
    }
  }

  return out;
}

const CACHE_MAX_ENTRIES = 1000;
const CACHE_MAX_CHARS = 2_000_000;

interface CacheEntry {
  blocks: MdBlock[];
  size: number;
}

const astCache = new Map<string, CacheEntry>();
let astCacheChars = 0;

/** Clears the AST cache (primarily for tests). */
export function clearMarkdownCache(): void {
  astCache.clear();
  astCacheChars = 0;
}

/**
 * Parses transcript message text into a safe, cached Markdown AST.
 */
export function parseTranscriptMarkdown(text: string): MdBlock[] {
  if (!text || !text.trim()) return [];

  const cached = astCache.get(text);
  if (cached) {
    // Refresh LRU order.
    astCache.delete(text);
    astCache.set(text, cached);
    return cached.blocks;
  }

  const normalized = text.replace(/\r\n/g, '\n');
  const tokens = markedInstance.lexer(normalized);
  const blocks = convertBlocks(tokens, 0);

  const entrySize = text.length;
  if (entrySize <= CACHE_MAX_CHARS / 4) {
    astCache.set(text, { blocks, size: entrySize });
    astCacheChars += entrySize;
    while (astCache.size > CACHE_MAX_ENTRIES || astCacheChars > CACHE_MAX_CHARS) {
      const oldestKey = astCache.keys().next().value;
      if (oldestKey === undefined) break;
      const oldest = astCache.get(oldestKey);
      astCache.delete(oldestKey);
      if (oldest) astCacheChars -= oldest.size;
    }
  }

  return blocks;
}

/** Copies text to the clipboard with a legacy execCommand fallback. */
export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // Fall through to textarea copy fallback.
    }
  }
  if (typeof document === 'undefined') return false;
  try {
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    ta.style.pointerEvents = 'none';
    document.body.appendChild(ta);
    ta.select();
    const ok = document.execCommand('copy');
    ta.remove();
    return ok;
  } catch {
    return false;
  }
}
