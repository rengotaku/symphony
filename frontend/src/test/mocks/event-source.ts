// Minimal EventSource stub for jsdom-based tests. Real EventSource is not
// available in jsdom; we just need to record instances and expose
// emit/error/open helpers so hooks under test can simulate the SSE lifecycle.

export interface MockEventSourceInstance {
  url: string;
  readyState: number;
  close(): void;
  emit(data: string): void;
  triggerOpen(): void;
  triggerError(): void;
  onopen: ((ev: Event) => void) | null;
  onmessage: ((ev: MessageEvent) => void) | null;
  onerror: ((ev: Event) => void) | null;
}

const instances: MockEventSourceInstance[] = [];

export class MockEventSource implements MockEventSourceInstance {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSED = 2;

  url: string;
  readyState: number = MockEventSource.CONNECTING;
  onopen: ((ev: Event) => void) | null = null;
  onmessage: ((ev: MessageEvent) => void) | null = null;
  onerror: ((ev: Event) => void) | null = null;

  constructor(url: string) {
    this.url = url;
    instances.push(this);
  }

  close(): void {
    this.readyState = MockEventSource.CLOSED;
  }

  triggerOpen(): void {
    this.readyState = MockEventSource.OPEN;
    this.onopen?.(new Event("open"));
  }

  emit(data: string): void {
    this.onmessage?.(new MessageEvent("message", { data }));
  }

  triggerError(): void {
    this.onerror?.(new Event("error"));
  }
}

export function getMockEventSources(): MockEventSourceInstance[] {
  return instances;
}

export function lastMockEventSource(): MockEventSourceInstance | undefined {
  return instances[instances.length - 1];
}

export function resetMockEventSources(): void {
  instances.length = 0;
}
