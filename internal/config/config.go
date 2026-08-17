// Package config loads chat-service settings from the environment.
package config

import (
	"os"
	"strings"
)

type Config struct {
	Port        string
	DatabaseURL string
	RedisURL    string

	// JWTSecret must equal the Django monolith's SECRET_KEY: rest_framework_simplejwt
	// signs access tokens with HS256 using SIGNING_KEY, which defaults to SECRET_KEY.
	JWTSecret string

	// InternalToken guards the /internal/* sync endpoints and the callbacks this
	// service makes back into the monolith. Must match CHAT_INTERNAL_TOKEN on the
	// Django side.
	InternalToken string

	// MonolithURL is the base URL of the Django backend, used for the
	// notification and unmatch callbacks (see internal/notify).
	MonolithURL string

	CloudinaryCloudName string
	CloudinaryAPIKey    string
	CloudinaryAPISecret string
	CloudinaryChatDir   string

	CORSOrigins []string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func Load() Config {
	origins := strings.Split(env("CORS_ALLOWED_ORIGINS", "http://localhost:3000"), ",")
	for i := range origins {
		origins[i] = strings.TrimSpace(origins[i])
	}

	return Config{
		Port:                env("PORT", "8090"),
		DatabaseURL:         env("DATABASE_URL", "postgres://postgres:postgres@localhost:5432/duo_chat?sslmode=disable"),
		RedisURL:            env("REDIS_URL", "redis://localhost:6379/0"),
		JWTSecret:           env("DJANGO_SECRET_KEY", "django-insecure-duo-dev-key-change-in-production-2024"),
		InternalToken:       env("CHAT_INTERNAL_TOKEN", "change-me-internal-token"),
		MonolithURL:         strings.TrimRight(env("MONOLITH_URL", "http://localhost:8000"), "/"),
		CloudinaryCloudName: env("CLOUDINARY_CLOUD_NAME", ""),
		CloudinaryAPIKey:    env("CLOUDINARY_API_KEY", ""),
		CloudinaryAPISecret: env("CLOUDINARY_API_SECRET", ""),
		CloudinaryChatDir:   env("CLOUDINARY_CHAT_FOLDER", "duo/chat_media"),
		CORSOrigins:         origins,
	}
}
