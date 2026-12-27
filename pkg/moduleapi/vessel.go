package moduleapi

// VesselPart is what a module adds to every vessel while it is on: its vessel image, mounted at
// /opt/poseidon-modules/<id> (Helm images.modules), and the ports the servers in it listen on.
type VesselPart struct {
	// Exposures are the module's servers, each published as <name>.<vessel>.<base domain>.
	Exposures []Exposure
}

// Exposure is one port a module's vessel image serves.
type Exposure struct {
	// Name is the subdomain label (POSEIDON_EXPOSED_URL_<NAME> in the pod); permanent once shipped.
	Name string
	Port int32
	// Public skips the gateway's sign-in, for a server that gates each request itself.
	Public bool
}
