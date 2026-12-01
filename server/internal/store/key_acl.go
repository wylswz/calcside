package store

// KeyACL is the workspace authority of an unbound API key. Resource keys
// carry no ACL: their bound id is the whole scope.
type KeyACL struct {
	Instances    KeyInstanceACL    `json:"instances"`
	Applications KeyApplicationACL `json:"applications"`
}

type KeyInstanceACL struct {
	View   bool `json:"view"`
	Run    bool `json:"run"`
	Create bool `json:"create"`
	Delete bool `json:"delete"`
}

type KeyApplicationACL struct {
	View   bool `json:"view"`
	Invoke bool `json:"invoke"`
	Create bool `json:"create"`
	Edit   bool `json:"edit"`
}

// Empty reports whether the ACL grants nothing. Empty keeps the legacy
// key semantics for keys created before ACLs existed.
func (a KeyACL) Empty() bool {
	return !a.Instances.View && !a.Instances.Run && !a.Instances.Create && !a.Instances.Delete &&
		!a.Applications.View && !a.Applications.Invoke && !a.Applications.Create && !a.Applications.Edit
}
