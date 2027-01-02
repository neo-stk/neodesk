# README pictures

`src/make.ts` draws the windows in dark and light, with the cursors of neode.sk's
home page: blue is you, lime is the person you help. They are the home page's own
pictures, so it needs a checkout of
[neodesk-website](https://github.com/neo-stk/neodesk-website):

```sh
node docs/assets/readme/src/make.ts ../neodesk-website
```

Run it again when those pictures change. Playwright comes from
`web-ui/node_modules`, or from `PLAYWRIGHT_MODULE`.

The logos are copies from [branding](https://github.com/neo-stk/branding).
