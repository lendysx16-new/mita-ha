The browser modules below are unmodified npm distributions.

| File | Package | Source in package |
|---|---|---|
| `preact.mjs` | [preact 10.27.3](https://www.npmjs.com/package/preact/v/10.27.3) | `dist/preact.module.js` |
| `htm.mjs` | [htm 3.1.1](https://www.npmjs.com/package/htm/v/3.1.1) | `dist/htm.module.js` |

The generated `hooks.mjs` bundles Preact hooks for both pages. The admin-only
`query.mjs` bundles TanStack Preact Query. Both use the same `preact.mjs`
runtime and hook implementation.
Run `npm ci --ignore-scripts` and `npm run build` from the repository root
after dependency changes. The build copies the Preact runtime and its license from
the installed package. Commit the browser modules and licenses with the lockfile.
The server does not need Node.js.

Package licenses are included alongside the modules.
