# Recordings of the old console for console/kit

The JSON files here are fixed records of what the Node console answered,
made while it still existed. They can't be recorded again. The Go tests
replay them and need no Node. Don't edit them: when a fix changes an
answer on purpose, the test lists that record as an intended difference
with the row id.

| File | What it holds | Replayed by |
|---|---|---|
| `setcookie_vectors.json` | the `Set-Cookie` headers of Express's `res.cookie(name, value, options)` for the options the console uses | `TestSetCookieMatchesExpress` (`cookies_test.go`) |
