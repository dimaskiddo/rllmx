package handler

import (
	"errors"
	"net/http"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/dimaskiddo/rllmx/internal/access/auth"
	"github.com/dimaskiddo/rllmx/internal/platform/redactor"
	"github.com/dimaskiddo/rllmx/internal/server"
)

// The name, full-name and email bounds are the ones the repository stores; a
// password is bounded by what bcrypt hashes.
var (
	userCreateRules = map[string]any{
		"name":     "bail|required|string|max_bytes:64|printable",
		"fullName": "bail|sometimes|string|max_bytes:128|printable",
		"email":    "bail|sometimes|string|max_bytes:320|printable",
		"password": "bail|required|string|max_bytes:72",
	}
	userUpdateRules = map[string]any{
		"name":     "bail|sometimes|nullable|string|max_bytes:64|printable",
		"fullName": "bail|sometimes|nullable|string|max_bytes:128|printable",
		"email":    "bail|sometimes|nullable|string|max_bytes:320|printable",
		"password": "bail|sometimes|string|max_bytes:72",
	}
)

// Users manages the dashboard's standard users. Every route is for
// the admin: the guard refuses them to a user role, and a user never sees
// another user's account.
type Users struct {
	Users *auth.Users
	Pass  auth.Passwords
	Log   redactor.Log
}

// userView is one account as the dashboard reads it: never the hash.
type userView struct {
	ID          string   `json:"id"`
	Username    string   `json:"username"`
	FullName    string   `json:"fullName,omitempty"`
	Email       string   `json:"email,omitempty"`
	CreatedAt   string   `json:"createdAt"`
	Keys        []string `json:"keys"`
	Provisioned bool     `json:"provisioned"`
}

func (h *Users) storeDown(c *gin.Context) bool {
	if h.Users == nil {
		storageDown(c)
		return false
	}
	return true
}

// List answers GET /api/users with every account and the keys assigned to it.
func (h *Users) List(c *gin.Context) {
	if !h.storeDown(c) {
		return
	}
	rc := c.Request.Context()
	users, err := h.Users.Read(rc)
	if err != nil {
		storageDown(c)
		return
	}
	owners, err := h.Users.Owners(rc)
	if err != nil {
		storageDown(c)
		return
	}
	out := make([]userView, 0, len(users))
	for _, u := range users {
		view := userView{ID: u.ID, Username: u.Username, FullName: u.FullName, Email: u.Email, CreatedAt: u.CreatedAt, Keys: []string{}, Provisioned: u.Provisioned}
		for key, id := range owners {
			if id == u.ID {
				view.Keys = append(view.Keys, key)
			}
		}
		sort.Strings(view.Keys)
		out = append(out, view)
	}
	c.JSON(http.StatusOK, gin.H{"users": out})
}

// Create answers POST /api/users: a name, an optional email and a password.
func (h *Users) Create(c *gin.Context) {
	if !h.storeDown(c) {
		return
	}
	var b struct {
		Name     string `json:"name"`
		FullName string `json:"fullName"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, userCreateRules, nil) {
		return
	}
	name, email, err := auth.CleanUser(b.Name, b.Email)
	if err != nil {
		userRefused(c, err)
		return
	}
	if err := auth.Judge(b.Password); err != nil {
		passwordRefused(c, err)
		return
	}
	hash, err := h.Pass.Hash(b.Password)
	if err != nil {
		flat(c, http.StatusInternalServerError, "Could not store the password")
		return
	}
	u, err := h.Users.Add(c.Request.Context(), func(id string) auth.User {
		return auth.User{ID: id, Username: name, Email: email, Hash: hash, FullName: b.FullName}
	})
	if err != nil {
		userRefused(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"user": userView{ID: u.ID, Username: u.Username, FullName: u.FullName, Email: u.Email, Keys: []string{}}})
}

// Update answers PUT /api/users/{id}: name, email and, when one is sent, a new
// password. A password reset ends that user's sessions and nobody else's.
func (h *Users) Update(c *gin.Context) {
	if !h.storeDown(c) {
		return
	}
	rc := c.Request.Context()
	u, ok := h.Users.Get(rc, c.Param("id"))
	if !ok {
		flat(c, http.StatusNotFound, "User not found")
		return
	}
	var b struct {
		Name     *string `json:"name"`
		FullName *string `json:"fullName"`
		Email    *string `json:"email"`
		Password string  `json:"password"`
	}
	if err := bindJSON(c, &b); err != nil {
		flat(c, http.StatusBadRequest, "Invalid request body")
		return
	}
	if !server.Check(c, &b, userUpdateRules, nil) {
		return
	}
	if b.Name != nil {
		u.Username = *b.Name
	}
	if b.FullName != nil {
		u.FullName = *b.FullName
	}
	if b.Email != nil {
		u.Email = *b.Email
	}
	if strings.TrimSpace(b.Password) != "" {
		if err := auth.Judge(b.Password); err != nil {
			passwordRefused(c, err)
			return
		}
		hash, err := h.Pass.Hash(b.Password)
		if err != nil {
			flat(c, http.StatusInternalServerError, "Could not store the password")
			return
		}
		u.Hash = hash
		u.Provisioned = false
	}
	if err := h.Users.Put(rc, u); err != nil {
		userRefused(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": userView{ID: u.ID, Username: u.Username, FullName: u.FullName, Email: u.Email, Provisioned: u.Provisioned}})
}

// SyncSSO answers POST /api/users/{id}/sso-sync: it re-applies the last name the
// provider supplied. The IdP is not called; only the stored copy is used.
func (h *Users) SyncSSO(c *gin.Context) {
	if !h.storeDown(c) {
		return
	}
	rc := c.Request.Context()
	u, ok := h.Users.Get(rc, c.Param("id"))
	if !ok {
		flat(c, http.StatusNotFound, "User not found")
		return
	}
	if !u.Provisioned || u.SSOName == "" {
		flat(c, http.StatusConflict, "That user has no name from the provider yet")
		return
	}
	u.FullName = u.SSOName
	if err := h.Users.Put(rc, u); err != nil {
		userRefused(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "fullName": u.FullName})
}

// Delete answers DELETE /api/users/{id}. The keys stay; the assignments go.
func (h *Users) Delete(c *gin.Context) {
	if !h.storeDown(c) {
		return
	}
	if err := h.Users.Delete(c.Request.Context(), c.Param("id")); err != nil {
		userRefused(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true})
}

// userRefused names the rule a write broke, without repeating a stored value.
func userRefused(c *gin.Context, err error) {
	switch {
	case errors.Is(err, auth.ErrUserMissing):
		flat(c, http.StatusNotFound, "User not found")
		return
	case errors.Is(err, auth.ErrUserTaken):
		flat(c, http.StatusConflict, "That name or email is already used")
		return
	case errors.Is(err, auth.ErrUserFull):
		flat(c, http.StatusConflict, "The user list is full")
		return
	case errors.Is(err, auth.ErrUserName):
		flat(c, http.StatusBadRequest, "The name must be 1 to 64 bytes with no control character")
		return
	case errors.Is(err, auth.ErrUserEmail):
		flat(c, http.StatusBadRequest, "The email must be one address")
		return
	case errors.Is(err, auth.ErrUserHash):
		flat(c, http.StatusBadRequest, "A user needs a password")
		return
	}
	storageDown(c)
}
