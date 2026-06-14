import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import path from "path";

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  server: {
    port: 5174,
    // `wt serve` 時は WT_PORT_API（同ブロックの api ポート）へ、無ければ :8080 へ
    proxy: { "/api": `http://localhost:${process.env.WT_PORT_API ?? "8080"}` },
  },
  build: {
    outDir: "../internal/static/dist",
    emptyOutDir: true,
  },
});
