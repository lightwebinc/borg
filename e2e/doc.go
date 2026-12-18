// Package e2e runs borg's version 2 host module in the overlay-engine host,
// in process, and asks it over HTTP through borg's own host client: the
// engine integration test (build plan F5). It is its own module, so the
// engine and its dependencies are never borg's.
package e2e
