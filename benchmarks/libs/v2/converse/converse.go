// Package converse adapts fantasy v2's Converse client on Bedrock, signed
// with SigV4 by adapters/bedrock/awsauth (static credentials), so the
// signing cost matches aws-sdk-go-v2's.
package converse

import (
	"net/http"

	"github.com/aws/aws-sdk-go-v2/credentials"

	"charm.land/fantasy/v2/adapters/bedrock"
	"charm.land/fantasy/v2/adapters/bedrock/awsauth"
	"charm.land/fantasy/v2/api/converse"
	"charm.land/fantasy/v2/benchmarks/libs"
	v2 "charm.land/fantasy/v2/benchmarks/libs/v2"
	bf "charm.land/fantasy/v2/internal/benchfixture"
	"charm.land/fantasy/v2/transport"
)

// Lib is the SigV4-signed Converse client.
func Lib() libs.Lib {
	return libs.Lib{Name: "fantasy v2 converse (SigV4)", API: bf.Converse, Role: libs.RoleV2, New: func(base string, hc *http.Client) libs.Client {
		auth := awsauth.NewSigV4(credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "secret", ""), "us-east-1")
		return v2.Client{M: &converse.Client{Transport: transport.Client{BaseURL: base, HTTP: hc, Auth: auth}, Adapter: bedrock.ConverseAdapter()},
			Model: "us.anthropic.claude-haiku-4-5-20251001-v1:0"}
	}}
}
