package server

import (
	"net/http"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (s *Server) searchFiles(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	var req v1.SearchFilesRequest
	if !readJSON(w, r, &req) {
		return
	}
	var out v1.SearchFilesResponse
	var err error
	if m.Backend == "local" {
		out, err = m.local.SearchFiles(r.Context(), req)
	} else {
		out, err = s.remoteIO(m.Backend).SearchFiles(r.Context(), m.ID, req)
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, http.StatusOK, out)
}

func (s *Server) patchFile(w http.ResponseWriter, r *http.Request) {
	m, ok := s.getIOTarget(w, r)
	if !ok {
		return
	}
	var req v1.PatchFileRequest
	if !readJSON(w, r, &req) {
		return
	}
	var out v1.PatchFileResponse
	var err error
	if m.Backend == "local" {
		out, err = m.local.PatchFile(r.Context(), req)
	} else {
		out, err = s.remoteIO(m.Backend).PatchFile(r.Context(), m.ID, req)
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	jsonResponse(w, http.StatusOK, out)
}
