import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  test: {
    environment: 'node',
    include: ['tests/**/*.test.ts'],
    // Mounting Element Plus views takes over 5 s on a busy machine.
    testTimeout: 20_000,
  },
})
