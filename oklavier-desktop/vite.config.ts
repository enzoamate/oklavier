import { defineConfig } from "vite";

// Tauri spawns this dev server (`pnpm dev`) before launching the Rust
// backend in dev mode. The dev port + strict mode keep the lifecycle
// deterministic: if 1420 is already taken, fail fast rather than
// silently pick another port the Rust side doesn't know about.
export default defineConfig({
  clearScreen: false,
  server: {
    port: 1420,
    strictPort: true,
  },
  build: {
    target: "es2021",
    minify: false,
    sourcemap: false,
  },
});
