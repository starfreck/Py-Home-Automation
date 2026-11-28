package auth

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/starfreck/omnihome-server/internal/db"
	"github.com/starfreck/omnihome-server/internal/model"
	"golang.org/x/crypto/bcrypt"
)

type contextKey string

const userContextKey contextKey = "authUser"

var (
	ErrUserExists    = errors.New("user with this email already exists")
	ErrInvalidCreds  = errors.New("invalid email or password")
	ErrUserNotFound  = errors.New("user not found")
	ErrTokenInvalid  = errors.New("invalid or expired authentication token")
)

type storedUser struct {
	ID           string    `json:"id"`
	Email        string    `json:"email"`
	PasswordHash string    `json:"password_hash"`
	Name         string    `json:"name"`
	CreatedAt    time.Time `json:"created_at"`
}

// DeviceCodeSession represents a pending or approved RFC 8628-style device authorization session.
type DeviceCodeSession struct {
	DeviceCode  string      `json:"device_code"`
	UserCode    string      `json:"user_code"`
	Fingerprint string      `json:"fingerprint"`
	Hostname    string      `json:"hostname"`
	Platform    string      `json:"platform"`
	Status      string      `json:"status"` // "pending", "approved", "expired"
	UserID      string      `json:"user_id,omitempty"`
	HubID       string      `json:"hub_id,omitempty"`
	HubName     string      `json:"hub_name,omitempty"`
	Token       string      `json:"token,omitempty"`
	User        *model.User `json:"user,omitempty"`
	CreatedAt   time.Time   `json:"created_at"`
	ExpiresAt   time.Time   `json:"expires_at"`
}

// Claims represents the JWT payload.
type Claims struct {
	UserID string `json:"user_id"`
	Email  string `json:"email"`
	jwt.RegisteredClaims
}

// AuthService handles user credentials and JWT lifecycle.
type AuthService struct {
	users              map[string]*model.User // email -> User
	usersByID          map[string]*model.User // id -> User
	deviceSessions     map[string]*DeviceCodeSession // deviceCode -> session
	sessionsByUserCode map[string]*DeviceCodeSession // userCode -> session
	database           *db.DB
	jwtSecret          []byte
	filePath           string
	mu                 sync.RWMutex
}

// NewAuthService initializes the user store and generates/loads the JWT signing key.
func NewAuthService() *AuthService {
	secret := os.Getenv("JWT_SECRET")
	if secret == "" {
		secret = "omnihome-cloud-sec-token-99887766-xyz-prod"
	}

	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = ".omnihome-data"
	}
	_ = os.MkdirAll(dataDir, 0700)
	filePath := filepath.Join(dataDir, "users.json")

	as := &AuthService{
		users:              make(map[string]*model.User),
		usersByID:          make(map[string]*model.User),
		deviceSessions:     make(map[string]*DeviceCodeSession),
		sessionsByUserCode: make(map[string]*DeviceCodeSession),
		jwtSecret:          []byte(secret),
		filePath:           filePath,
	}

	as.loadFromDisk()

	if len(as.users) == 0 {
		// Seed default administrator / developer tenant
		_, _, _ = as.Register("admin@omnihome.local", "omnihome123", "Admin")
	}

	return as
}

// SetDB links SQLite database, loads existing users or migrates in-memory users.
func (as *AuthService) SetDB(d *db.DB) {
	as.mu.Lock()
	defer as.mu.Unlock()
	as.database = d
	if d == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	users, err := d.GetAllUsers(ctx)
	if err == nil && len(users) > 0 {
		for _, u := range users {
			as.users[u.Email] = u
			as.usersByID[u.ID] = u
		}
	} else if len(as.users) > 0 {
		for _, u := range as.users {
			_ = d.SaveUser(ctx, u)
		}
	}
}

func (as *AuthService) loadFromDisk() {
	if as.filePath == "" {
		return
	}
	data, err := os.ReadFile(as.filePath)
	if err != nil {
		return
	}

	var list []storedUser
	if err := json.Unmarshal(data, &list); err != nil {
		return
	}

	for _, su := range list {
		u := &model.User{
			ID:           su.ID,
			Email:        su.Email,
			PasswordHash: su.PasswordHash,
			Name:         su.Name,
			CreatedAt:    su.CreatedAt,
		}
		as.users[u.Email] = u
		as.usersByID[u.ID] = u
	}
}

func (as *AuthService) saveToDisk() {
	if as.filePath == "" {
		return
	}
	list := make([]storedUser, 0, len(as.users))
	for _, u := range as.users {
		list = append(list, storedUser{
			ID:           u.ID,
			Email:        u.Email,
			PasswordHash: u.PasswordHash,
			Name:         u.Name,
			CreatedAt:    u.CreatedAt,
		})
	}
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return
	}
	tmp := as.filePath + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err == nil {
		_ = os.Rename(tmp, as.filePath)
	}
}

// Register creates a new user account and returns the user object and a JWT token.
func (as *AuthService) Register(email, password, name string) (*model.User, string, error) {
	as.mu.Lock()
	defer as.mu.Unlock()

	normEmail := strings.ToLower(strings.TrimSpace(email))
	if normEmail == "" || len(password) < 6 {
		return nil, "", errors.New("valid email and minimum 6 character password required")
	}

	if _, exists := as.users[normEmail]; exists {
		return nil, "", ErrUserExists
	}

	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, "", fmt.Errorf("hashing password: %w", err)
	}

	userID := fmt.Sprintf("usr-%d", time.Now().UnixNano()%1000000)
	if normEmail == "admin@omnihome.local" {
		userID = "usr-admin-default"
	}

	u := &model.User{
		ID:           userID,
		Email:        normEmail,
		PasswordHash: string(hash),
		Name:         name,
		CreatedAt:    time.Now(),
	}

	as.users[normEmail] = u
	as.usersByID[userID] = u
	as.saveToDisk()
	if as.database != nil {
		go func(usr *model.User) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = as.database.SaveUser(ctx, usr)
		}(u)
	}

	token, err := as.GenerateToken(u)
	if err != nil {
		return nil, "", err
	}

	return u, token, nil
}

// Login validates user credentials and returns the user object and a new JWT token.
func (as *AuthService) Login(email, password string) (*model.User, string, error) {
	as.mu.RLock()
	normEmail := strings.ToLower(strings.TrimSpace(email))
	u, exists := as.users[normEmail]
	as.mu.RUnlock()

	if !exists {
		return nil, "", ErrInvalidCreds
	}

	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte(password)); err != nil {
		return nil, "", ErrInvalidCreds
	}

	token, err := as.GenerateToken(u)
	if err != nil {
		return nil, "", err
	}

	return u, token, nil
}

// GenerateToken creates a signed 30-day JWT.
func (as *AuthService) GenerateToken(u *model.User) (string, error) {
	claims := Claims{
		UserID: u.ID,
		Email:  u.Email,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(30 * 24 * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			Issuer:    "omnihome-cloud",
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(as.jwtSecret)
}

// ValidateToken parses and validates a JWT token string.
func (as *AuthService) ValidateToken(tokenStr string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenStr, &Claims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return as.jwtSecret, nil
	})

	if err != nil {
		return nil, ErrTokenInvalid
	}

	if claims, ok := token.Claims.(*Claims); ok && token.Valid {
		return claims, nil
	}

	return nil, ErrTokenInvalid
}

// GetUserByID looks up a user by their unique ID.
func (as *AuthService) GetUserByID(id string) (*model.User, bool) {
	as.mu.RLock()
	defer as.mu.RUnlock()
	u, ok := as.usersByID[id]
	return u, ok
}

// ExtractToken finds JWT from Authorization header or 'token' URL query parameter.
func ExtractToken(r *http.Request) string {
	authHeader := r.Header.Get("Authorization")
	if authHeader != "" {
		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			return strings.TrimSpace(parts[1])
		}
	}
	// Fallback to URL query parameter (critical for browser & edge WebSocket handshakes)
	return r.URL.Query().Get("token")
}

// Middleware creates an HTTP middleware that enforces JWT authentication.
func (as *AuthService) Middleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tokenStr := ExtractToken(r)
		if tokenStr == "" {
			http.Error(w, `{"error":"missing authorization token"}`, http.StatusUnauthorized)
			return
		}

		claims, err := as.ValidateToken(tokenStr)
		if err != nil {
			http.Error(w, `{"error":"invalid or expired token"}`, http.StatusUnauthorized)
			return
		}

		ctx := context.WithValue(r.Context(), userContextKey, claims)
		next(w, r.WithContext(ctx))
	}
}

// GetUserFromContext extracts the authenticated claims from the request context.
func GetUserFromContext(r *http.Request) (*Claims, bool) {
	claims, ok := r.Context().Value(userContextKey).(*Claims)
	return claims, ok
}

// CreateDeviceCode generates a device_code and human-friendly user_code session.
func (as *AuthService) CreateDeviceCode(fingerprint, hostname, platform string) *DeviceCodeSession {
	as.mu.Lock()
	defer as.mu.Unlock()

	now := time.Now()
	// Prune expired sessions
	for k, s := range as.deviceSessions {
		if now.After(s.ExpiresAt) {
			delete(as.deviceSessions, k)
			delete(as.sessionsByUserCode, s.UserCode)
		}
	}

	b := make([]byte, 24)
	_, _ = rand.Read(b)
	deviceCode := hex.EncodeToString(b)

	// Short readable code: e.g. HOME-7842
	num := (now.UnixNano() / 1000) % 10000
	userCode := fmt.Sprintf("HOME-%04d", num)
	if _, exists := as.sessionsByUserCode[userCode]; exists {
		userCode = fmt.Sprintf("HOME-%04d", (num+1337)%10000)
	}

	sess := &DeviceCodeSession{
		DeviceCode:  deviceCode,
		UserCode:    userCode,
		Fingerprint: fingerprint,
		Hostname:    hostname,
		Platform:    platform,
		Status:      "pending",
		CreatedAt:   now,
		ExpiresAt:   now.Add(5 * time.Minute),
	}

	as.deviceSessions[deviceCode] = sess
	as.sessionsByUserCode[userCode] = sess
	return sess
}

// GetDeviceSessionByUserCode retrieves an active device code session by its short user code.
func (as *AuthService) GetDeviceSessionByUserCode(userCode string) (*DeviceCodeSession, bool) {
	as.mu.RLock()
	defer as.mu.RUnlock()

	normCode := strings.ToUpper(strings.TrimSpace(userCode))
	sess, ok := as.sessionsByUserCode[normCode]
	if !ok || time.Now().After(sess.ExpiresAt) {
		return nil, false
	}
	return sess, true
}

// ApproveDeviceSession marks a device authorization request as approved by the tenant user.
func (as *AuthService) ApproveDeviceSession(userCode string, u *model.User, hubID, hubName string) (*DeviceCodeSession, error) {
	as.mu.Lock()
	defer as.mu.Unlock()

	normCode := strings.ToUpper(strings.TrimSpace(userCode))
	sess, ok := as.sessionsByUserCode[normCode]
	if !ok {
		return nil, errors.New("authorization session not found or already consumed")
	}
	if time.Now().After(sess.ExpiresAt) {
		sess.Status = "expired"
		return nil, errors.New("authorization session has expired")
	}

	token, err := as.GenerateToken(u)
	if err != nil {
		return nil, err
	}

	sess.UserID = u.ID
	sess.User = u
	sess.HubID = hubID
	sess.HubName = hubName
	sess.Token = token
	sess.Status = "approved"

	return sess, nil
}

// PollDeviceSession checks the status of a device authorization request by device_code.
func (as *AuthService) PollDeviceSession(deviceCode string) (*DeviceCodeSession, bool) {
	as.mu.RLock()
	defer as.mu.RUnlock()

	sess, ok := as.deviceSessions[deviceCode]
	if !ok {
		return nil, false
	}
	if time.Now().After(sess.ExpiresAt) {
		sess.Status = "expired"
	}
	return sess, true
}
