package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"noteai/internal/auth"
	"noteai/internal/store"
)

type authRequest struct {
	Handle   string `json:"handle"`
	Password string `json:"password"`
	Code     string `json:"code"`
}

type authResponse struct {
	Token string     `json:"token"`
	User  store.User `json:"user"`
}

func (a *API) register(w http.ResponseWriter, r *http.Request) {
	if a.cfg.Registration == "closed" {
		writeErr(w, http.StatusForbidden, "registration is closed")
		return
	}

	var in authRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if a.cfg.Registration == "code" {
		if a.cfg.RegistrationCode == "" || !auth.EqualSecret(in.Code, a.cfg.RegistrationCode) {
			writeErr(w, http.StatusForbidden, "invalid registration code")
			return
		}
	}

	handle := auth.NormalizeHandle(in.Handle)
	if err := auth.ValidateHandle(handle); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := auth.ValidatePassword(in.Password); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		a.log.Error("hash password", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create user")
		return
	}
	user, err := a.store.CreateUser(r.Context(), handle, hash)
	if errors.Is(err, store.ErrUserExists) {
		writeErr(w, http.StatusConflict, "handle is already taken")
		return
	}
	if err != nil {
		a.log.Error("create user", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create user")
		return
	}

	if count, err := a.store.CountUsers(r.Context()); err == nil && count == 1 {
		moved, err := a.store.ClaimOrphanNotes(r.Context(), user.ID)
		if err != nil {
			a.log.Error("claim orphan notes", "err", err)
		} else if moved > 0 {
			a.log.Info("claimed notes for first user", "user", user.Handle, "notes", moved)
		}
	}

	resp, err := a.issueToken(r, user)
	if err != nil {
		a.log.Error("issue token", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create session")
		return
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (a *API) login(w http.ResponseWriter, r *http.Request) {
	var in authRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	handle := auth.NormalizeHandle(in.Handle)
	if handle == "" || in.Password == "" {
		writeErr(w, http.StatusBadRequest, "handle and password are required")
		return
	}
	user, err := a.store.GetUserByHandle(r.Context(), handle)
	if errors.Is(err, store.ErrNotFound) {
		writeErr(w, http.StatusUnauthorized, "invalid handle or password")
		return
	}
	if err != nil {
		a.log.Error("get user", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot log in")
		return
	}
	if !auth.VerifyPassword(user.PasswordHash, in.Password) {
		writeErr(w, http.StatusUnauthorized, "invalid handle or password")
		return
	}
	resp, err := a.issueToken(r, user.User)
	if err != nil {
		a.log.Error("issue token", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot create session")
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (a *API) issueToken(r *http.Request, user store.User) (authResponse, error) {
	token, hash, err := auth.NewToken()
	if err != nil {
		return authResponse{}, err
	}
	if err := a.store.SetUserToken(r.Context(), user.ID, hash); err != nil {
		return authResponse{}, err
	}
	return authResponse{Token: token, User: user}, nil
}

func (a *API) me(w http.ResponseWriter, r *http.Request) {
	id := userIDFrom(r.Context())
	if id == 0 {
		writeJSON(w, http.StatusOK, store.User{ID: 0, Handle: "dev"})
		return
	}
	user, err := a.store.GetUserByID(r.Context(), id)
	if err != nil {
		a.log.Error("get current user", "err", err)
		writeErr(w, http.StatusInternalServerError, "cannot load user")
		return
	}
	writeJSON(w, http.StatusOK, user)
}
