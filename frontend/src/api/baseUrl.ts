// `VITE_API_BASE_URL` の解決を一箇所に集約する。
//
// SPA のネストルート（例: `/runs/:itemId`）で ky/EventSource に空文字や
// `/` 始まりでない値を渡すと「現在の URL からの相対」として解決され、
// `/runs/api/metrics/<id>` のような誤 URL を叩いてしまう。これを避けるため、
// 未定義/空文字どちらの場合も常に `window.location.origin + "/"` を返す。
//
// SSR / SSG 対応で `window` が無い文脈に出ても落ちないよう、フォールバックは
// この helper の内側に閉じ込める。
export function resolveApiBaseUrl(
  envBase: string | undefined,
  origin: string
): string {
  if (envBase && envBase.length > 0) {
    return envBase;
  }
  return `${origin}/`;
}

function safeOrigin(): string {
  if (typeof window !== "undefined" && window.location?.origin) {
    return window.location.origin;
  }
  return "http://localhost";
}

export const API_BASE_URL = resolveApiBaseUrl(
  import.meta.env.VITE_API_BASE_URL,
  safeOrigin()
);
