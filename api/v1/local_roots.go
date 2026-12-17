package v1

import "time"

// LocalRoot describes one host directory authorized for local machine access.
type LocalRoot struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Path      string    `json:"path"`
	Default   bool      `json:"default"`
	CreatedAt time.Time `json:"created_at"`
}

// AddLocalRootRequest authorizes an additional host directory as a local root.
type AddLocalRootRequest struct {
	Path string `json:"path"`
	Name string `json:"name,omitempty"`
}

// ListLocalRootsResponse reports the default workspace followed by dynamic authorized roots.
type ListLocalRootsResponse struct {
	Roots []LocalRoot `json:"roots"`
}
