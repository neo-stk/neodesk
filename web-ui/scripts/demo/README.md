# The demo (demo.neode.sk)

A build of the console that needs no server. Visitors click Sign in and
get a full console as an admin of the sample company Fernhill IT: devices,
people, rules, settings, reports, and remote sessions to devices that each
draw their own desktop (Windows, Windows Server, macOS, Linux, a Linux
server, a phone). Everything they change stays in their browser
(localStorage) until they press Reset demo; nothing is sent anywhere.

How it works:

- `ND_DEMO=1 npm run build` sets `__ND_DEMO__`. Then `src/hooks.client.ts`
  starts `src/lib/demo/install.ts` before the app: it replaces fetch,
  WebSocket, EventSource and sendBeacon, and the responder
  (`src/lib/demo/responder.ts`) answers every request from the recording.
  Writes are applied to the recorded answers by their shape (see the
  responder's header). In every other build the flag is false and none of
  this is in the bundle.
- `demo/snapshot.json.gz` is the recording: every GET answer of a seeded
  test instance, made by `crawl.ts`. Dates in it move forward to today
  when the demo loads, so it doesn't age.
- `build.ts` turns the recording into `build/demo/data.json`, one strings
  file per language (this tree's language files with the demo's own strings
  from `strings.json`) and the server's files the pages load by address. `nginx.conf` serves the
  result.

## Build

From the repository root, in the dev image:

```sh
cd web-ui
ND_DEMO=1 npm run build
node scripts/demo/build.ts demo/snapshot.json.gz build
```

`build/` is then the whole site. Check it with nginx and `check.ts`,
which opens every page, tab and first row and lists missing answers,
unexpected answers, page errors and any request that left the page:

```sh
docker run -d --name nd-demo-web --network bdgo -v "$PWD/build:/usr/share/nginx/html:ro" \
  -v "$PWD/scripts/demo/nginx.conf:/etc/nginx/conf.d/default.conf:ro" nginx:alpine
docker run --rm --network bdgo -v "$PWD:/work" -v bdgo-webui-nm:/work/node_modules -w /work \
  -e ND_URL=http://nd-demo-web mcr.microsoft.com/playwright:v1.64.1-noble node scripts/demo/check.ts
```

## Record again

When pages or API answers change, record a new snapshot from a test
instance with the demo seed (lead/go/tools/stack.sh), renamed to Fernhill
IT (lead/docs-pass/rename.py), with a normal build of this tree:

```sh
stack.sh up demosnap ND_DEV_MOCK_REMOTE=1
docker run --rm --network bdgo -v "$PWD:/work" -v bdgo-webui-nm:/work/node_modules \
  -v bdgo-demosnap-secrets:/stack/secrets:ro -e ND_URL=http://bdgo-demosnap:5000 -w /work \
  mcr.microsoft.com/playwright:v1.64.1-noble node scripts/demo/crawl.ts demo/snapshot.json.gz
```

The crawl blocks every write, signs in as the admin, opens every page,
tab, row and link, then asks every GET path the source names with the IDs
the lists hold, and the bootstrap in every language. It takes about 25
minutes.
