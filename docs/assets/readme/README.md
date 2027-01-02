# README pictures

`src/make.ts` draws them in the look of neode.sk's home page, in dark and
light: blue is you, lime is the person you help, teal is the session you share.
The windows in them are the home page's own pictures, so it needs a checkout of
[neodesk-website](https://github.com/neo-stk/neodesk-website):

```sh
node docs/assets/readme/src/make.ts ../neodesk-website
```

Run it again when those pictures change. Playwright comes from
`web-ui/node_modules`, or from `PLAYWRIGHT_MODULE`.
