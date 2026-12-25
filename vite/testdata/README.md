# Real Vite builds

`vite7` holds output of Vite 7.3.8 and `vite8` output of Vite 8.4.6, copied
unchanged. Each build used `build.manifest: true` and the settings below. To
rebuild one, put its sources under `src/` and run `vite build`. The other
folders are written by hand.

## workers

Settings: entry `src/main.ts`, `worker.format: "es"`, `build.sourcemap: true`,
`build.assetsInlineLimit: 0`.

```ts
// src/main.ts
const plain = new Worker(new URL("./worker.ts", import.meta.url), { type: "module" })
const odd = new Worker(new URL("./my worker (1).ts", import.meta.url), { type: "module" })
console.log(plain, odd)

// src/worker.ts, where picture.svg is <svg xmlns="http://www.w3.org/2000/svg"/>
import picture from "./picture.svg"
const nested = new Worker(new URL("./nested.ts", import.meta.url), { type: "module" })
postMessage([picture, nested])

// src/my worker (1).ts
postMessage("odd")

// src/nested.ts
postMessage("nested")
```

## order and order-html

`order` was built from the entries `src/last.ts`, `src/first.ts`, `src/x1.ts`,
`src/x2.ts`, `src/own-first.ts`, `src/own-last.ts` and `src/print.css`.
`order-html` holds the pages the same Vite wrote when its entries were one HTML
page per script, such as
`<script type="module" src="/src/last.ts"></script>`, without the blank line at the end. Each `.css` file holds one
rule with its own name.

```ts
// src/last.ts
import {reset} from "./reset"; import {theme} from "./theme"; import "./main.css"
// src/first.ts
import "./first.css"; import {reset} from "./reset"; import {theme} from "./theme"
// src/theme.ts, which imports another shared chunk
import {tokens} from "./tokens"; import "./theme.css"
// src/reset.ts, src/tokens.ts, src/shared.ts
import "./reset.css"
// src/own-first.ts
import "./own-first.css"; import {s} from "./shared"
// src/own-last.ts
import {s} from "./shared"; import "./own-last.css"
// src/x1.ts imports only tokens and src/x2.ts only reset, which keeps them shared
```

## one-stylesheet

Settings: `build.cssCodeSplit: false`, entries `src/own-first.ts` and
`src/own-last.ts` from `order`.

## root-style and the other one-stylesheet folders

The builds below share these sources and `build.assetsInlineLimit: 0`. Packages
were installed with `npm ci --ignore-scripts`. `style.css`, at the Vite root, has
one rule for `.root`, `src/main.css` for `.main` and `src/b.css` for `.b`.

```ts
// src/plain.ts, which uses no CSS
console.log("plain")
// src/lazyonly.ts
document.onclick=()=>import("../style.css")
// src/lazy.ts
import "./main.css"; document.onclick=()=>import("../style.css")
// src/glob.ts
import "./main.css"; const g=import.meta.glob("../*.css"); document.onclick=()=>Object.values(g).forEach(f=>f())
// src/urlonly.ts
console.log(new URL("../style.css", import.meta.url).href)
// src/both.ts
import "./main.css"; console.log(new URL("../style.css", import.meta.url).href); document.onclick=()=>import("../style.css")
// src/other.ts
import "./b.css"; console.log("other")
```

| Folder | Entries | Other settings |
|---|---|---|
| `root-style-lazy-only` | `src/lazyonly.ts`, `src/plain.ts` | |
| `root-style-lazy-with-css` | `src/lazy.ts`, `src/plain.ts` | |
| `root-style-glob` | `src/glob.ts`, `src/plain.ts` | |
| `root-style-lazy-hidden` | `src/lazy.ts`, `src/plain.ts` | `renderBuiltUrl` below |
| `root-style-asset-hidden` | `src/urlonly.ts`, `src/plain.ts` | `renderBuiltUrl` below |
| `root-style-style-entry` | `src/plain.ts`, `style.css` | |
| `one-stylesheet-one-entry` | `src/own-last.ts` from `order` | `build.cssCodeSplit: false` |
| `one-stylesheet-own-style` | `src/both.ts`, `src/other.ts`, `src/plain.ts` | `build.cssCodeSplit: false` |

The hidden builds take asset names out of the scripts:

```ts
experimental: {
  renderBuiltUrl: (file, { hostType }) =>
    hostType === "js" ? { runtime: `window.__asset("${Buffer.from(file).toString("base64")}")` } : undefined,
}
```

## own-style and own-style-one-stylesheet

Entry `src/newurl.ts`, with `build.assetsInlineLimit: 0`. The second folder also
sets `build.cssCodeSplit: false`. `style.css` is at the Vite root. A `?url`
import isn't used here because Vite then writes the file's absolute path into
the manifest.

```ts
// src/newurl.ts
import "./own-last.css"; console.log(new URL("../style.css", import.meta.url).href)
```
