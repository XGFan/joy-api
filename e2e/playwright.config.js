const { defineConfig } = require('@playwright/test');

module.exports = defineConfig({
  use: { baseURL: 'http://127.0.0.1:18181' },
  webServer: [
    { command: 'node fixture.js', url: 'http://127.0.0.1:18181/openapi.json' },
    { command: 'go run ./cmd/api-docs serve --addr 127.0.0.1:18182 --config e2e/config.yaml',
      cwd: '..', url: 'http://127.0.0.1:18182/healthz' },
  ],
});
