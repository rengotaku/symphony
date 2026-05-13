import { describe, it, expect } from "vitest";
import { resolveApiBaseUrl } from "./baseUrl";

describe("resolveApiBaseUrl", () => {
  const origin = "http://example.test";

  it("falls back to `${origin}/` when VITE_API_BASE_URL is undefined", () => {
    expect(resolveApiBaseUrl(undefined, origin)).toBe("http://example.test/");
  });

  // issue #71 の本丸: `.env.production` で `VITE_API_BASE_URL=` のように
  // 空文字を set すると ky が相対 URL 解決を試みて `/runs/api/metrics/...`
  // を叩いてしまう。空文字でも origin 付きの絶対 URL に戻ることを保証する。
  it("falls back to `${origin}/` when VITE_API_BASE_URL is an empty string", () => {
    expect(resolveApiBaseUrl("", origin)).toBe("http://example.test/");
  });

  it("uses the explicit value when VITE_API_BASE_URL is set", () => {
    expect(resolveApiBaseUrl("http://example.com:9999", origin)).toBe(
      "http://example.com:9999"
    );
  });
});
