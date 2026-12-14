import { defineConfig, type Plugin } from 'vite';
import react from '@vitejs/plugin-react';
import tailwindcss from '@tailwindcss/vite';
import { fileURLToPath, URL } from 'node:url';

// FR-FE-013: fail the build if one emitted chunk contains both UI libraries.
// The app shell is allowed to carry antd; the HeroUI page must not import it.
function uiChunkBoundary(): Plugin {
  return {
    name: 'mh-ui-chunk-boundary',
    apply: 'build',
    generateBundle(_, bundle) {
      const antd = /\/node_modules\/(?:antd\/|@ant-design\/pro-components\/)/;
      const heroui = /\/node_modules\/@heroui\//;
      const violations: string[] = [];
      for (const [file, output] of Object.entries(bundle)) {
        if (output.type !== 'chunk') continue;
        const modules = Object.keys(output.modules).map((id) => id.replace(/\\/g, '/'));
        const antdIds = modules.filter((id) => antd.test(id));
        const heroIds = modules.filter((id) => heroui.test(id));
        if (antdIds.length > 0 && heroIds.length > 0) {
          violations.push(`${file} (antd: ${antdIds.slice(0, 3).join(', ')}; heroui: ${heroIds.slice(0, 3).join(', ')})`);
        }
      }
      if (violations.length > 0) {
        this.error(`FR-FE-013 violated: chunks contain both antd and HeroUI: ${violations.join(' | ')}`);
      }
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), uiChunkBoundary()],
  resolve: {
    alias: {
      '@': fileURLToPath(new URL('./src', import.meta.url)),
    },
  },
  server: {
    port: 5173,
    proxy: {
      '/api': 'http://127.0.0.1:18080',
      '/healthz': 'http://127.0.0.1:18080',
    },
  },
  build: {
    outDir: 'dist',
    emptyOutDir: true,
    sourcemap: false,
  },
});
