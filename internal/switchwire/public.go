package switchwire

// RemainingCheckinsHeader reports the journal capacity of an agent after an accepted owner request.
const RemainingCheckinsHeader = "X-Epochalypse-Remaining-Checkins"

// PublicManifest retains authenticated enrollment and the agent's accepted release state.
type PublicManifest struct {
	Version              int       `json:"version"`
	Certificate          []byte    `json:"certificate"`
	CertificateSignature []byte    `json:"certificate_signature"`
	Accepted             Envelope  `json:"accepted"`
	Release              *Envelope `json:"release,omitempty"`
}
