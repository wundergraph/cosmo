import { fileURLToPath } from 'node:url';

const composition = fileURLToPath(new URL('../../composition/', import.meta.url));
const shim = fileURLToPath(new URL(`./${process.env.ENGINE_SHIM ?? 'capture-shim.ts'}`, import.meta.url));

export default {
  plugins: [
    {
      enforce: 'pre',
      name: 'stand-in-for-composition',
      async resolveId(source, importer) {
        if (!importer?.startsWith(`${composition}tests/`) || !/\/src(\/index)?$/.test(source)) {
          return null;
        }
        return shim;
      },
    },
  ],
  resolve: { alias: [{ find: /^graphql$/, replacement: `${composition}node_modules/graphql/index.js` }] },
  root: composition,
  server: { fs: { strict: false } },
  test: {
    // The cache on disk would keep the stand-in of an earlier run.
    fsModuleCache: false,
    alias: [
      { find: /^graphql$/, replacement: `${composition}node_modules/graphql/index.js` },
      { find: /^vitest$/, replacement: `${composition}node_modules/vitest/dist/index.js` },
    ],
  },
};
