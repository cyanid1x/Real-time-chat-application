package config

import "testing"

func TestFromLookupValidatesSettings(t *testing.T) {
	validSecret := "0123456789abcdef0123456789abcdef"
	validDSN := "postgres://postgres:pw@localhost:5432/chat_db?sslmode=disable"

	t.Run("refuses missing AUTH_SECRET", func(t *testing.T) {
		_, err := FromLookup(func(k string) string {
			if k == "DATABASE_URL" {
				return validDSN
			}
			return ""
		})
		if err == nil {
			t.Fatal("expected error when AUTH_SECRET is missing")
		}
	})

	t.Run("refuses short AUTH_SECRET", func(t *testing.T) {
		_, err := FromLookup(func(k string) string {
			switch k {
			case "DATABASE_URL":
				return validDSN
			case "AUTH_SECRET":
				return "too-short-secret"
			default:
				return ""
			}
		})
		if err == nil {
			t.Fatal("expected error when AUTH_SECRET is shorter than 32 chars")
		}
	})

	t.Run("refuses placeholder AUTH_SECRET", func(t *testing.T) {
		_, err := FromLookup(func(k string) string {
			switch k {
			case "DATABASE_URL":
				return validDSN
			case "AUTH_SECRET":
				return "replace-with-a-strong-random-secret"
			default:
				return ""
			}
		})
		if err == nil {
			t.Fatal("expected error when AUTH_SECRET is a placeholder")
		}
	})

	t.Run("refuses wildcard ALLOWED_ORIGIN", func(t *testing.T) {
		_, err := FromLookup(func(k string) string {
			switch k {
			case "DATABASE_URL":
				return validDSN
			case "AUTH_SECRET":
				return validSecret
			case "ALLOWED_ORIGIN":
				return "*"
			default:
				return ""
			}
		})
		if err == nil {
			t.Fatal("expected error when ALLOWED_ORIGIN is *")
		}
	})

	t.Run("loads valid configuration with defaults", func(t *testing.T) {
		cfg, err := FromLookup(func(k string) string {
			switch k {
			case "DATABASE_URL":
				return validDSN
			case "AUTH_SECRET":
				return validSecret
			default:
				return ""
			}
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if cfg.Port != DefaultPort || cfg.AllowedOrigin != DefaultAllowedOrigin {
			t.Fatalf("unexpected defaults: %+v", cfg)
		}
	})
}
