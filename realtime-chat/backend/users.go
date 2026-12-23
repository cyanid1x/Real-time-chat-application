package main

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type updateProfileRequest struct {
	AvatarURL string `json:"avatar_url"`
}

func validateAvatarURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", nil
	}
	if len(trimmed) > 2048 {
		return "", errors.New("avatar_url must be 2048 characters or fewer")
	}
	parsed, err := url.ParseRequestURI(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("avatar_url must be a valid http:// or https:// URL")
	}
	return trimmed, nil
}

func profileHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	switch r.Method {
	case http.MethodGet:
		var user User
		err := DB.QueryRowContext(
			r.Context(),
			`SELECT id, username, COALESCE(avatar_url, ''), created_at
			 FROM users
			 WHERE id = $1`,
			userID,
		).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to load profile")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"user": user})

	case http.MethodPut:
		var req updateProfileRequest
		if err := decodeJSON(w, r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid JSON request body")
			return
		}
		avatarURL, err := validateAvatarURL(req.AvatarURL)
		if err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}

		var user User
		err = DB.QueryRowContext(
			r.Context(),
			`UPDATE users
			 SET avatar_url = NULLIF($1, '')
			 WHERE id = $2
			 RETURNING id, username, COALESCE(avatar_url, ''), created_at`,
			avatarURL, userID,
		).Scan(&user.ID, &user.Username, &user.AvatarURL, &user.CreatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusNotFound, "user not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update profile")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"message": "profile updated",
			"user":    user,
		})

	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func escapeILIKE(term string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return replacer.Replace(term)
}

func searchUsersHandler(w http.ResponseWriter, r *http.Request, userID int64) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	query := strings.TrimSpace(r.URL.Query().Get("search"))
	if query == "" {
		writeJSON(w, http.StatusOK, map[string]any{"users": []User{}})
		return
	}
	if len(query) > 50 {
		writeError(w, http.StatusBadRequest, "search query must be 50 characters or fewer")
		return
	}

	pattern := "%" + escapeILIKE(query) + "%"
	rows, err := DB.QueryContext(
		r.Context(),
		`SELECT id, username, COALESCE(avatar_url, ''), created_at
		 FROM users
		 WHERE id <> $1 AND username ILIKE $2 ESCAPE '\'
		 ORDER BY username ASC
		 LIMIT 25`,
		userID, pattern,
	)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to search users")
		return
	}
	defer rows.Close()

	users := make([]User, 0)
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.AvatarURL, &u.CreatedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to read user row")
			return
		}
		users = append(users, u)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "error iterating user search results")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}
