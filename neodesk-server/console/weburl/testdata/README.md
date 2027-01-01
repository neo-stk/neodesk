# Recordings of the old console for console/weburl

`names.json.gz` is a fixed record of what the URL parser of Node 22 made of
international host names. It can't be recorded again. `names_test.go`
replays it. Don't edit it: an intended difference goes into the test.

It holds `new URL('http://<name>/').hostname` for a label with one
character outside ASCII: every such character up to U+1FFFF and every 257th
beyond, once between two letters (`inside`) and once at the start of the
label (`first`), plus a list of whole names (`names`).

More than 15,000 whole addresses are in `../../ssrfguard/testdata` (`parse`).
