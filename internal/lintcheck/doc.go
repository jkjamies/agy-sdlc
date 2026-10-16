// Package lintcheck holds the module's lint rules, on its source as the Go
// parser reads it: Google's Go Style Guide, where a parser can hold it, a
// file for each of its sections, and the module's own rules, where the
// Security standard and the Go conventions say how code must be written.
// Each finding names its file, its line and the guide's section. go test
// ./... runs them, and so does CI. It has no code; its tests are the rules.
package lintcheck
