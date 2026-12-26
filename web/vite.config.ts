import react from "@vitejs/plugin-react";
import { defineConfig } from "vite";

// The console is embedded in the localaws binary (internal/console) and
// served at /_localaws/ui/. `npm run dev` serves it from Vite instead and
// talks to a localaws on http://localhost:4566 (see src/aws.ts).
export default defineConfig({
  plugins: [react()],
  base: "/_localaws/ui/",
  build: {
    outDir: "../internal/console/dist",
    emptyOutDir: true,
    chunkSizeWarningLimit: 4096,
  },
});
