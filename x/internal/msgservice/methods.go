// Package msgservice selects executable methods without changing the wire schema.
package msgservice

import (
	"fmt"
	"slices"

	"google.golang.org/grpc"
)

// Only returns a copy for the transaction router. The original descriptor must
// retain all request and response types for decoding historical transactions.
func Only(desc grpc.ServiceDesc, names ...string) *grpc.ServiceDesc {
	all := desc.Methods
	desc.Methods = nil
	for _, method := range all {
		if slices.Contains(names, method.MethodName) {
			desc.Methods = append(desc.Methods, method)
		}
	}
	if len(desc.Methods) != len(names) {
		panic(fmt.Sprintf("unknown or duplicate method in %s: %v", desc.ServiceName, names))
	}
	return &desc
}
