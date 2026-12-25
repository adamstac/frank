import { defineConfig } from "vite";

export default defineConfig({
  input: "src/main.ts",
  server: { origin: "http://127.0.0.1:5173" },
  build: { manifest: true },
});
