import {build} from 'esbuild';
import {copyFile} from 'node:fs/promises';

const vendor = 'mita/web/assets/vendor';
async function bundle(name, contents) {
  await build({
    stdin: {contents, resolveDir: process.cwd()},
    bundle: true, minify: true, format: 'esm', outfile: vendor + '/' + name + '.mjs',
    plugins: [{
      name: 'shared-preact',
      setup(builder) {
        builder.onResolve({filter: /^preact$/}, () => ({path: './preact.mjs', external: true}));
        if (name !== 'hooks') {
          builder.onResolve({filter: /^preact\/hooks$/}, () => ({path: './hooks.mjs', external: true}));
        }
      },
    }],
  });
}

await copyFile('node_modules/preact/dist/preact.module.js', vendor + '/preact.mjs');
await copyFile('node_modules/preact/LICENSE', vendor + '/preact.LICENSE.txt');

// The subscription page needs hooks without the admin query client.
await bundle('hooks', "export * from 'preact/hooks';");
await bundle('query', "export {QueryClient, useQuery, useMutation, isCancelledError} from '@tanstack/preact-query';");
for (const name of ['preact-query', 'query-core']) {
  await copyFile('node_modules/@tanstack/' + name + '/LICENSE', vendor + '/' + name + '.LICENSE.txt');
}
