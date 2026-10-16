// Package lintcheck holds lint rules of the module's own, on its source as
// the Go parser reads it, where the Security standard and the Go
// conventions say how code must be written: go test ./... runs them, and so
// does CI. It has no code; its tests are the rules.
package lintcheck
