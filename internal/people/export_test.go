package people

// The fake cluster, for the tests of the whole sign-in, which need the API and so stand outside this package.
type (
	Stored      = stored
	FakeCluster = cluster
)

var Fake = fake
