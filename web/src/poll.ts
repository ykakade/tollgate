import { UnauthorizedError } from './api';

export interface Loaded<T> {
  data: T | undefined;
  error: Error | undefined;
  // loading is true while a read runs. The last data stays visible.
  loading: boolean;
}

// refreshMs is the time between two reads of the admin API.
export const refreshMs = 10_000;

// readTimeoutMs is the longest time that one read can take. The largest
// response is the Keys page on a large account, about 3.4 MB. At the Slow
// 3G rate of 400 kbit/s, it takes about 68 s. The limit of 120 s leaves
// margin and stops a read that hangs.
export const readTimeoutMs = 120_000;

const timeoutMessage = `The admin API did not answer in ${readTimeoutMs / 1000} s. The dashboard tries again.`;

// Poller runs one read at a time, stops its timer while the tab is hidden,
// and ignores an answer from an aborted read.
export class Poller<T> {
  private key: string;
  private state: Loaded<T> = { data: undefined, error: undefined, loading: true };
  private controller: AbortController | undefined;
  private readTimer: ReturnType<typeof setTimeout> | undefined;
  private pollTimer: ReturnType<typeof setTimeout> | undefined;
  private readSeq = 0;
  private reading = false;
  private lastDataAt: number | undefined;
  private started = false;
  private stopped = false;
  private readonly now: () => number;

  constructor(
    private readonly load: (signal: AbortSignal) => Promise<T>,
    key: string,
    private readonly emit: (state: Loaded<T>) => void,
    private readonly onUnauthorized: () => void,
    private readonly visible: () => boolean = () => true,
    now: () => number = () => Date.now(),
  ) {
    this.key = key;
    this.now = now;
  }

  start(): void {
    if (this.started) return;
    this.started = true;
    this.refresh();
  }

  setKey(key: string): void {
    if (key === this.key) return;
    this.key = key;
    this.abortRead();
    this.lastDataAt = undefined;
    this.refresh();
  }

  visibilityChanged(): void {
    if (!this.visible()) {
      this.clearPoll();
      return;
    }
    this.refresh();
  }

  stop(): void {
    this.stopped = true;
    this.abortRead();
    this.clearPoll();
  }

  private canRead(): boolean {
    return this.started && !this.stopped && !this.reading && this.visible();
  }

  private emitState(next: Loaded<T>): void {
    this.state = next;
    if (!this.stopped) this.emit(next);
  }

  private refresh(): void {
    this.clearPoll();
    if (!this.canRead()) return;
    const age = this.lastDataAt === undefined ? Infinity : this.now() - this.lastDataAt;
    if (age >= refreshMs) this.read();
    else this.schedule(refreshMs - age);
  }

  private schedule(delay: number): void {
    this.clearPoll();
    if (!this.canRead()) return;
    this.pollTimer = setTimeout(() => {
      this.pollTimer = undefined;
      this.read();
    }, Math.max(0, delay));
  }

  private read(): void {
    this.clearPoll();
    if (!this.canRead()) return;
    this.reading = true;
    const id = ++this.readSeq;
    const controller = new AbortController();
    this.controller = controller;
    this.emitState({ ...this.state, loading: true });
    this.readTimer = setTimeout(() => {
      if (id !== this.readSeq) return;
      this.readSeq++;
      this.finish();
      controller.abort();
      this.emitState({ ...this.state, error: new Error(timeoutMessage), loading: false });
      this.schedule(refreshMs);
    }, readTimeoutMs);

    this.load(controller.signal).then(
      (data) => {
        if (id !== this.readSeq) return;
        this.finish();
        this.lastDataAt = this.now();
        this.emitState({ data, error: undefined, loading: false });
        this.schedule(refreshMs);
      },
      (e: unknown) => {
        if (id !== this.readSeq) return;
        this.finish();
        if (e instanceof UnauthorizedError) this.onUnauthorized();
        this.emitState({ ...this.state, error: e instanceof Error ? e : new Error(String(e)), loading: false });
        this.schedule(refreshMs);
      },
    );
  }

  private finish(): void {
    this.reading = false;
    this.controller = undefined;
    this.clearReadTimer();
  }

  private abortRead(): void {
    this.readSeq++;
    this.reading = false;
    this.controller?.abort();
    this.controller = undefined;
    this.clearReadTimer();
  }

  private clearReadTimer(): void {
    if (this.readTimer !== undefined) {
      clearTimeout(this.readTimer);
      this.readTimer = undefined;
    }
  }

  private clearPoll(): void {
    if (this.pollTimer !== undefined) {
      clearTimeout(this.pollTimer);
      this.pollTimer = undefined;
    }
  }
}
