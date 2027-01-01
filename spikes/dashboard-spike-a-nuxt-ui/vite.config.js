import { defineConfig } from 'vite';
import vue from '@vitejs/plugin-vue';
import ui from '@nuxt/ui/vite';

export default defineConfig({
  plugins: [
    vue(),
    ui({
      router: false,
      ui: {
        colors: {
          primary: 'amber',
          neutral: 'slate',
        },
      },
    }),
  ],
  resolve: {
    alias: {
      // Force runtime-only build: all SFC templates are precompiled by @vitejs/plugin-vue.
      // This guarantees zero runtime template compilation and no unsafe-eval requirement.
      vue: 'vue/dist/vue.runtime.esm-bundler.js',
    },
  },
  build: {
    sourcemap: false,
    cssCodeSplit: false,
    rollupOptions: {
      output: {
        entryFileNames: 'assets/app-[hash].js',
        chunkFileNames: 'assets/chunk-[hash].js',
        assetFileNames: 'assets/[name]-[hash][extname]',
      },
    },
  },
});
