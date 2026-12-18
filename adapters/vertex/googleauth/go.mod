module charm.land/fantasy/v2/adapters/vertex/googleauth

go 1.27.0

replace charm.land/fantasy/v2 => ../../..

require (
	charm.land/fantasy/v2 v2.0.0-00010101000000-000000000000
	golang.org/x/oauth2 v0.38.0
)

require (
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
)
