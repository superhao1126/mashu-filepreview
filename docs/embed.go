package docs

import _ "embed"

// APIDocsHTML is the standalone, zero-dependency interactive API documentation
// page that can either be shared directly as a single HTML file or served at /docs.
//
//go:embed api-docs.html
var APIDocsHTML []byte
