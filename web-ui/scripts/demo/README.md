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
- The chat works over its socket, so it has its own part
  (`src/lib/demo/chat.ts`): it holds the recorded conversations and takes
  what a visitor writes. Nobody answers there.
- `demo/snapshot.json.gz` is the recording: every GET answer of a seeded
  test instance, made by `crawl.ts`. Dates in it move forward to today
  when the demo loads, so it doesn't age.
- `build.ts` turns the recording into `build/demo/data.json`, one strings
  file per language (this tree's language files with the demo's own strings
  from `strings.json`) and the server's files the pages load by address. `nginx.conf` serves the
  result.

## Build

From the repository root, with `web-ui`'s dependencies installed:

```sh
cd web-ui
ND_DEMO=1 npm run build
node scripts/demo/build.ts demo/snapshot.json.gz build
```

`build/` is then the whole site, and shows the version of the tree it was
built from (`VERSION`). Check it with nginx and `check.ts`, which opens
every page, tab and first row and lists missing answers, unexpected answers,
page errors and any request that left the page:

```sh
docker network create nd-demo
docker run -d --name nd-demo-web --network nd-demo -v "$PWD/build:/usr/share/nginx/html:ro" \
  -v "$PWD/scripts/demo/nginx.conf:/etc/nginx/conf.d/default.conf:ro" nginx:alpine
docker run --rm --network nd-demo -v "$PWD:/work" -w /work \
  -e ND_URL=http://nd-demo-web mcr.microsoft.com/playwright:v1.64.1-noble node scripts/demo/check.ts
```

## Record again

When pages or API answers change, record a new snapshot. It needs a build
of this tree in `web-ui/build` (for its list of pages), and in `<bin dir>`
the `neodesk-server` and `devseed` of this tree, the server with its web
app embedded. CI's artifact `test-server` has both. From the repository
root:

```sh
export RUNNER_TEMP=/tmp/nd-demo GITHUB_WORKSPACE=$PWD
ND_DEV_MOCK_REMOTE=1 STACK_RELEASES=github SESSION_MAX_PER_USER= \
  .github/test-stack/up.sh start demosnap <bin dir>
until docker exec ndgo-demosnap test -f /stack/ready; do sleep 2; done
docker exec ndgo-demosnap node /repo/web-ui/scripts/demo/fill.ts
sudo chmod -R a+rX $RUNNER_TEMP/ndgo-demosnap/secrets
cd web-ui
docker run --rm --network ndgo --shm-size 1g -v "$PWD:/work" -w /work \
  -v $RUNNER_TEMP/ndgo-demosnap/secrets:/stack/secrets:ro -e ND_URL=http://ndgo-demosnap:5000 \
  mcr.microsoft.com/playwright:v1.64.1-noble node scripts/demo/crawl.ts demo/snapshot.json.gz
docker rm -f ndgo-demosnap
```

`fill.ts` renames the seed to Fernhill IT and adds what only the demo
shows, such as an update that waits for approval or a Mac whose app was
deleted. New sample data for the demo goes there, not into
`cmd/devseed`: the goldens and browser tests use that seed.
`STACK_RELEASES=github` shows the published NeoDesk releases.

The crawl blocks every write, signs in as the admin, opens every page,
tab, row and link, then asks every GET path the source names with the IDs
the lists hold, and the bootstrap in every language. `ND_PAGES` browser
pages (6) share the work, which takes a few minutes. Facts about the
machine it ran on are replaced by those of an invented server.

Before committing the snapshot, search it for names, addresses and IDs that
aren't invented.
