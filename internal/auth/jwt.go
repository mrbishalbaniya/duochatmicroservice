// Package auth verifies the JWTs the monolith's rest_framework_simplejwt
// already issues (HS256, signed with Django SECRET_KEY, claim "user_id"), so
// a user stays logged in across both services with zero extra login step.
package auth

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/golang-jwt/jwt/v5"
)

const ContextUserIDKey = "user_id"

// AccessClaims mirrors the payload rest_framework_simplejwt puts on access
// tokens: token_type, exp, iat, jti, user_id.
type AccessClaims struct {
	UserID    int64  `json:"user_id"`
	TokenType string `json:"token_type"`
	jwt.RegisteredClaims
}

var (
	ErrMissingToken = errors.New("missing token")
	ErrNotAccess    = errors.New("not an access token")
)

func ParseAccessToken(tokenString, secret string) (int64, error) {
	claims := &AccessClaims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(t *jwt.Token) (interface{}, error) {
		return []byte(secret), nil
	}, jwt.WithValidMethods([]string{"HS256"}))
	if err != nil {
		return 0, err
	}
	if !token.Valid {
		return 0, jwt.ErrTokenInvalidClaims
	}
	if claims.TokenType != "" && claims.TokenType != "access" {
		return 0, ErrNotAccess
	}
	if claims.UserID == 0 {
		return 0, jwt.ErrTokenInvalidClaims
	}
	return claims.UserID, nil
}

func extractToken(c *gin.Context) string {
	if h := c.GetHeader("Authorization"); h != "" {
		if strings.HasPrefix(strings.ToLower(h), "bearer ") {
			return strings.TrimSpace(h[7:])
		}
	}
	if q := c.Query("token"); q != "" {
		return q
	}
	if q := c.Query("ticket"); q != "" {
		return q
	}
	if cookie, err := c.Cookie("duo_access"); err == nil && cookie != "" {
		return cookie
	}
	return ""
}

// RequireAuth verifies the token (JWT bearer/cookie, or query params for
// WebSocket upgrades) and stores the resulting user id in the context.
func RequireAuth(secret string) gin.HandlerFunc {
	return func(c *gin.Context) {
		token := extractToken(c)
		if token == "" {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"detail": "Authentication required."})
			return
		}
		userID, err := ParseAccessToken(token, secret)
		if err != nil {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"detail": "Invalid or expired token."})
			return
		}
		c.Set(ContextUserIDKey, userID)
		c.Next()
	}
}

func UserID(c *gin.Context) int64 {
	v, ok := c.Get(ContextUserIDKey)
	if !ok {
		return 0
	}
	id, _ := v.(int64)
	return id
}

// IssueWSTicket mints a short-lived access-style JWT the client can pass as
// ?token= when opening the WebSocket, without exposing the long-lived
// bearer token in a URL/query string.
func IssueWSTicket(secret string, userID int64, ttl time.Duration) (string, error) {
	claims := AccessClaims{
		UserID:    userID,
		TokenType: "access",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString([]byte(secret))
}
