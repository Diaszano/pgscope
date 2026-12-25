//go:build !cgo

package sqlparse

// The parser is C code: without cgo the build stops here, with this name among the first errors.
var _ = pgscope_requires_cgo_set_CGO_ENABLED_1_and_install_a_C_compiler
