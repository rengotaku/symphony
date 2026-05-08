// Package etc embeds static configuration templates for symphony.
package etc

import _ "embed"

//go:embed tinyproxy.conf.tmpl
var TinyproxyConfTemplate string
