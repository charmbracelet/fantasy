// Package other declares a type whose name collides with one in schema's
// tests, to check $defs naming.
package other

// Node is recursive, like schema's test Node.
type Node struct {
	Next []Node `json:"next"`
}
