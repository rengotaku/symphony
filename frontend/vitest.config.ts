import { defineConfig } from "vitest/config";
import react from "@vitejs/plugin-react";
import path from "path";

export default defineConfig({
  plugins: [react()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  test: {
    globals: true,
    environment: "jsdom",
    // jsdom デフォルトの `http://localhost/` だと `API_BASE_URL` フォールバック
    // (`window.location.origin + "/"`) が MSW handlers (`http://localhost:8080`) と
    // 一致しない。テスト環境では :8080 を origin として固定する。
    environmentOptions: {
      jsdom: { url: "http://localhost:8080/" },
    },
    setupFiles: ["./src/test/setup.ts"],
    coverage: {
      provider: "v8",
      reporter: ["text", "json", "json-summary", "html"],
      include: ["src/**/*.{ts,tsx}"],
      exclude: [
        "src/test/**",
        "src/main.tsx",
        "src/vite-env.d.ts",
        // shared-react-ui primitive: shipped to every template via compose
        // even when not referenced by app code. Coverage is enforced via
        // shared-react-ui's gallery, not via per-template integration.
        "src/components/ui/time-picker.tsx",
      ],
    },
  },
});
