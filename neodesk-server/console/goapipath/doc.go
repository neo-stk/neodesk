// Package goapipath is what the console's thin route groups share: the
// routes that take a request, build a path on the API server from it and
// hand the API server's answer back.
//
// # Paths
//
// A value from a request goes into an API path only through
// AssertSafeAPIID or SafeSegment (lib/goApiPath.js, lib/goApiProxy.js):
// one path segment of letters, digits and . _ : @ % + -, never "." and
// never with ".." in it. The refusal is an error whose text starts with
// "Invalid ", which IsInvalid reports and the routes answer with 400.
// The client in package goapi checks the whole path before every call.
//
// # Passing a call on
//
// ProxyToGo and ProxyBinaryToGo call the API server and answer with what
// it said (lib/goApiProxy.js). PathOf builds the path of such a call from
// the route's parameters, and RequestBody is req.body for the call.
//
// # What a route makes of a text
//
// ParseInt and Slice are the JavaScript functions the routes used on a
// value of the query: parseInt and String.prototype.slice.
package goapipath
