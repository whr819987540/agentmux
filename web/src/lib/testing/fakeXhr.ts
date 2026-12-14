import { vi } from 'vitest';

type ProgressHandler = (ev: { lengthComputable: boolean; loaded: number; total: number }) => void;

/** Minimal XMLHttpRequest stand-in for tests of `uploadFile` and its callers. */
export class FakeXhr {
  static instances: FakeXhr[] = [];
  /** Called on `send`; replies 200 with a stored path by default. Replace to control replies. */
  static responder: (xhr: FakeXhr) => void = (xhr) => xhr.reply(200, { path: '/srv/uploads/clip-x' });

  method = '';
  url = '';
  withCredentials = false;
  status = 0;
  responseText = '';
  body: unknown = null;
  upload: { onprogress: ProgressHandler | null } = { onprogress: null };
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onabort: (() => void) | null = null;

  open(method: string, url: string): void {
    this.method = method;
    this.url = url;
  }

  send(body: unknown): void {
    this.body = body;
    FakeXhr.instances.push(this);
    FakeXhr.responder(this);
  }

  /** The uploaded `file` field of the multipart body. */
  get file(): File | null {
    const value = this.body instanceof FormData ? this.body.get('file') : null;
    return value instanceof File ? value : null;
  }

  progress(loaded: number, total: number): void {
    this.upload.onprogress?.({ lengthComputable: true, loaded, total });
  }

  reply(status: number, body: unknown): void {
    this.status = status;
    this.responseText = typeof body === 'string' ? body : JSON.stringify(body);
    this.onload?.();
  }

  fail(): void {
    this.onerror?.();
  }
}

export function installFakeXhr(responder?: (xhr: FakeXhr) => void): typeof FakeXhr {
  FakeXhr.instances = [];
  FakeXhr.responder = responder ?? ((xhr) => xhr.reply(200, { path: '/srv/uploads/clip-x' }));
  vi.stubGlobal('XMLHttpRequest', FakeXhr);
  return FakeXhr;
}
