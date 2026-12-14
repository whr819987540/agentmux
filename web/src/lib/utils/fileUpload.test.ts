import { describe, expect, it } from 'vitest';
import {
  DEFAULT_UPLOAD_MAX_MB,
  collectDroppedFiles,
  describeUploadProgress,
  effectiveUploadMaxMb,
  formatBytes,
  formatUploadedPathsForTerminal,
  hasDraggedFiles,
  isValidUploadMaxMb,
  joinNamesForToast,
  splitBySizeLimit,
  uploadFileName,
  uploadLimitBytes,
} from './fileUpload';

describe('upload limit', () => {
  it('accepts integers in 1–4096 MB and falls back to 100 MB otherwise', () => {
    expect(DEFAULT_UPLOAD_MAX_MB).toBe(100);
    for (const ok of [1, 100, 4096]) expect(isValidUploadMaxMb(ok)).toBe(true);
    for (const bad of [0, -1, 4097, 1.5, NaN, null, undefined, '100']) {
      expect(isValidUploadMaxMb(bad)).toBe(false);
    }
    expect(effectiveUploadMaxMb(250)).toBe(250);
    expect(effectiveUploadMaxMb(null)).toBe(100);
    expect(effectiveUploadMaxMb(0)).toBe(100);
    expect(uploadLimitBytes(2)).toBe(2 * 1024 * 1024);
    expect(uploadLimitBytes(undefined)).toBe(100 * 1024 * 1024);
  });

  it('splits files at the byte limit (a file exactly at the limit is accepted)', () => {
    const files = [{ size: 10 }, { size: 11 }, { size: 0 }];
    expect(splitBySizeLimit(files, 10)).toEqual({
      accepted: [{ size: 10 }, { size: 0 }],
      oversized: [{ size: 11 }],
    });
  });
});

describe('drag & drop helpers', () => {
  it('detects external file drags but not in-page tree drags or links', () => {
    expect(hasDraggedFiles(['Files'])).toBe(true);
    expect(hasDraggedFiles(['text/uri-list', 'Files'])).toBe(true);
    expect(hasDraggedFiles(['application/x-agentmux-node'])).toBe(false);
    expect(hasDraggedFiles(['text/uri-list'])).toBe(false);
    expect(hasDraggedFiles(null)).toBe(false);
  });

  it('collects dropped files in order and reports folders instead of uploading them', () => {
    const a = new File(['a'], 'a.pdf');
    const b = new File(['b'], 'b.txt');
    const folder = new File([], 'photos');
    const result = collectDroppedFiles({
      items: [
        { kind: 'file', getAsFile: () => a, webkitGetAsEntry: () => ({ isDirectory: false }) },
        { kind: 'string', getAsFile: () => null },
        {
          kind: 'file',
          getAsFile: () => folder,
          webkitGetAsEntry: () => ({ isDirectory: true, name: 'photos' }),
        },
        { kind: 'file', getAsFile: () => b },
      ],
    });
    expect(result.files).toEqual([a, b]);
    expect(result.directories).toEqual(['photos']);

    // Without `items` (older engines) fall back to `files`
    expect(collectDroppedFiles({ files: [a, b] })).toEqual({ files: [a, b], directories: [] });
    expect(collectDroppedFiles(null)).toEqual({ files: [], directories: [] });
  });
});

describe('formatting', () => {
  it('names nameless clipboard blobs after their type', () => {
    expect(uploadFileName({ name: 'report.pdf', type: 'application/pdf' })).toBe('report.pdf');
    expect(uploadFileName({ name: '', type: 'image/png' })).toBe('clipboard.png');
    expect(uploadFileName({ type: 'image/svg+xml' })).toBe('clipboard.svg');
    expect(uploadFileName({ name: '', type: '' })).toBe('clipboard.bin');
  });

  it('types every path at the cursor, quoting only when needed', () => {
    expect(formatUploadedPathsForTerminal(['/srv/u/clip-a.pdf', '/srv/my dir/clip-b.txt'])).toBe(
      "/srv/u/clip-a.pdf '/srv/my dir/clip-b.txt' ",
    );
    expect(formatUploadedPathsForTerminal([])).toBe('');
  });

  it('formats sizes, progress and name lists', () => {
    expect(formatBytes(512)).toBe('512 B');
    expect(formatBytes(1536)).toBe('1.5 KB');
    expect(formatBytes(100 * 1024 * 1024)).toBe('100 MB');
    expect(formatBytes(3 * 1024 * 1024 * 1024)).toBe('3.0 GB');

    expect(describeUploadProgress('a.pdf', 0, 1, 0.5, 2048)).toBe('正在上传 a.pdf · 50% / 2.0 KB');
    expect(describeUploadProgress('b.txt', 1, 3, 1.2, 10)).toBe('正在上传 b.txt (2/3) · 100% / 10 B');
    expect(describeUploadProgress('c', 0, 1, NaN, 0)).toBe('正在上传 c · 0% / 0 B');

    expect(joinNamesForToast(['a', 'b'])).toBe('a、b');
    expect(joinNamesForToast(['a', 'b', 'c', 'd'])).toBe('a、b、c 等 4 个');
  });
});
