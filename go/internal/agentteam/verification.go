package agentteam

// VerificationPin identifies the current check within one run. The
// candidate and check are digests, never raw evidence or command text.
type VerificationPin struct {
	Revision  int    `json:"revision"`
	Attempt   int    `json:"attempt"`
	Index     int    `json:"index"`
	Worker    string `json:"worker"`
	Candidate string `json:"candidate"`
	Check     string `json:"check"`
}

// VerificationSlot is installed by the trusted plan writer when the step
// enters verification. A takeover changes the lease, not the pin.
type VerificationSlot struct {
	VerificationPin
	State       string `json:"state"`
	Intent      string `json:"intent,omitempty"`
	LeaseDigest string `json:"lease_digest,omitempty"`
}
