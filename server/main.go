package main

import (
	"bytes"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/starfreck/omnihome-server/internal/ai"
	"github.com/starfreck/omnihome-server/internal/auth"
	"github.com/starfreck/omnihome-server/internal/db"
	"github.com/starfreck/omnihome-server/internal/hub"
	"github.com/starfreck/omnihome-server/internal/model"
	"github.com/starfreck/omnihome-server/internal/service"
	"github.com/starfreck/omnihome-server/internal/storage"
)

// FrameBroadcaster distributes live MJPEG camera frames from edge to HTTP streams.
type FrameBroadcaster struct {
	mu        sync.RWMutex
	listeners map[string]map[chan []byte]struct{}
	latest    map[string][]byte
}

func newFrameBroadcaster() *FrameBroadcaster {
	return &FrameBroadcaster{
		listeners: make(map[string]map[chan []byte]struct{}),
		latest:    make(map[string][]byte),
	}
}

func (fb *FrameBroadcaster) register(userID string, ch chan []byte) {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if _, ok := fb.listeners[userID]; !ok {
		fb.listeners[userID] = make(map[chan []byte]struct{})
	}
	fb.listeners[userID][ch] = struct{}{}
}

func (fb *FrameBroadcaster) unregister(userID string, ch chan []byte) {
	fb.mu.Lock()
	defer fb.mu.Unlock()
	if userListeners, ok := fb.listeners[userID]; ok {
		delete(userListeners, ch)
	}
}

func (fb *FrameBroadcaster) broadcast(userID string, frame []byte) {
	fb.mu.Lock()
	fb.latest[userID] = frame
	userListeners := make([]chan []byte, 0, len(fb.listeners[userID]))
	for ch := range fb.listeners[userID] {
		userListeners = append(userListeners, ch)
	}
	fb.mu.Unlock()

	for _, ch := range userListeners {
		select {
		case ch <- frame:
		default:
		}
	}
}

func (fb *FrameBroadcaster) getLatest(userID string) []byte {
	fb.mu.RLock()
	defer fb.mu.RUnlock()
	return fb.latest[userID]
}

//go:embed web/*
var webFiles embed.FS

func main() {
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	// 1. Initialize Core Services
	authService := auth.NewAuthService()
	aiService := ai.NewService()
	frameBroadcaster := newFrameBroadcaster()

	var eventHub *hub.Hub
	var deviceMgr *service.DeviceManager

	// Client state update callback
	onDeviceUpdate := func(userID string, dev *model.Device) {
		if eventHub != nil {
			eventHub.BroadcastToUser(userID, "device_update", dev)
		}
	}

	// Activity ledger callback
	onActivity := func(userID string, act *model.ActivityItem) {
		if eventHub != nil {
			eventHub.BroadcastToUser(userID, "activity_event", act)
		}
	}

	// Inbound message from Web or Flutter app client
	onClientMessage := func(userID string, msg model.WSMessage) {
		switch msg.Type {
		case "toggle":
			if payload, ok := msg.Payload.(map[string]interface{}); ok {
				if id, ok := payload["id"].(string); ok {
					dev, err := deviceMgr.ToggleDevice(userID, id)
					if err == nil {
						// Forward action to specific Edge Hub if mapped
						_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
							"device_id": id,
							"gpio_pin":  dev.GPIOPin,
							"action":    "toggle",
							"state":     dev.State,
						})
					}
				}
			}
		case "set_state":
			if payload, ok := msg.Payload.(map[string]interface{}); ok {
				id, _ := payload["id"].(string)
				state, _ := payload["state"].(bool)
				valFloat, _ := payload["value"].(float64)
				dev, err := deviceMgr.SetDeviceState(userID, id, state, int(valFloat))
				if err == nil {
					_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
						"device_id": id,
						"gpio_pin":  dev.GPIOPin,
						"action":    "set_state",
						"state":     state,
						"value":     int(valFloat),
					})
				}
			}
		case "scene":
			if payload, ok := msg.Payload.(map[string]interface{}); ok {
				if id, ok := payload["id"].(string); ok {
					if err := deviceMgr.ApplyScene(userID, id); err == nil {
						eventHub.BroadcastToUser(userID, "scene_activated", map[string]string{"id": id})
						// Notify edge hubs to sync all pin states
						_ = eventHub.SendCommandToEdge(userID, "", "sync_devices", deviceMgr.GetAllDevices(userID))
					}
				}
			}
		case "clear_activity":
			deviceMgr.ClearActivities(userID)
			eventHub.BroadcastToUser(userID, "activity_cleared", map[string]string{"status": "cleared"})
		}
	}

	// Inbound message from Edge Hardware CLI
	onEdgeMessage := func(userID, hubID string, msg model.WSMessage) {
		switch msg.Type {
		case "edge_online":
			isMock := false
			pins := []int{}
			hubName := ""
			location := ""
			if payload, ok := msg.Payload.(map[string]interface{}); ok {
				if m, ok := payload["mock"].(bool); ok {
					isMock = m
				}
				if n, ok := payload["name"].(string); ok && n != "" {
					hubName = n
				}
				if loc, ok := payload["location"].(string); ok && loc != "" {
					location = loc
				}
				if pList, ok := payload["pins"].([]interface{}); ok {
					for _, p := range pList {
						if pNum, ok := p.(float64); ok {
							pins = append(pins, int(pNum))
						}
					}
				}
			}
			deviceMgr.RecordEdgeOnline(userID, hubID, hubName, location, isMock, pins)
			eventHub.BroadcastToUser(userID, "edge_status", map[string]interface{}{
				"online":   true,
				"hub_id":   hubID,
				"name":     hubName,
				"location": location,
				"is_mock":  isMock,
			})
			// Push initial device configuration and enrolled face profiles to this specific edge device
			_ = eventHub.SendCommandToEdge(userID, hubID, "init_config", map[string]interface{}{
				"devices": deviceMgr.GetDevicesByHub(userID, hubID),
			})
			_ = eventHub.SendCommandToEdge(userID, hubID, "sync_face_profiles", deviceMgr.GetFaceProfiles(userID))
			_ = eventHub.SendCommandToEdge(userID, hubID, "sync_settings", deviceMgr.GetSettings(userID))
			_ = eventHub.SendCommandToEdge(userID, hubID, "sync_cameras", deviceMgr.GetCamerasByHub(userID, hubID))

		case "telemetry":
			rawBytes, _ := json.Marshal(msg.Payload)
			var tel model.Telemetry
			if err := json.Unmarshal(rawBytes, &tel); err == nil {
				deviceMgr.UpdateTelemetryFromEdge(userID, tel)
				eventHub.BroadcastToUser(userID, "telemetry", tel)
			}

		case "action_result":
			if payload, ok := msg.Payload.(map[string]interface{}); ok {
				devID, _ := payload["device_id"].(string)
				state, _ := payload["state"].(bool)
				valFloat, _ := payload["value"].(float64)
				val := int(valFloat)
				if devID != "" {
					dev, err := deviceMgr.SetDeviceState(userID, devID, state, val)
					if err == nil {
						eventHub.BroadcastToUser(userID, "device_update", dev)
					}
				}
			}

		case "activity_event":
			rawBytes, _ := json.Marshal(msg.Payload)
			var act model.ActivityItem
			if err := json.Unmarshal(rawBytes, &act); err == nil {
				deviceMgr.LogActivity(userID, act.Category, act.Message, act.Source)
			}

		case "camera_frame", "camera_snapshot":
			rawBytes, _ := json.Marshal(msg.Payload)
			var snap model.CameraSnapshot
			if err := json.Unmarshal(rawBytes, &snap); err == nil {
				if snap.DataURL != "" {
					parts := strings.Split(snap.DataURL, ",")
					if len(parts) == 2 {
						if imgBytes, err := base64.StdEncoding.DecodeString(parts[1]); err == nil {
							frameBroadcaster.broadcast(userID, imgBytes)
							if snap.CameraID != "" {
								frameBroadcaster.broadcast(userID+"/"+snap.CameraID, imgBytes)
							}
						}
					}
				}
				if msg.Type == "camera_snapshot" {
					saved := deviceMgr.AddSnapshot(userID, snap)
					eventHub.BroadcastToUser(userID, "camera_snapshot", saved)
				}
			}

		case "camera_scan":
			rawBytes, _ := json.Marshal(msg.Payload)
			var scanRes model.BiometricScanResult
			if err := json.Unmarshal(rawBytes, &scanRes); err == nil {
				deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Biometric face match on %s (%.1f%%)", scanRes.CameraID, scanRes.Confidence*100), "camera")
				eventHub.BroadcastToUser(userID, "camera_scan", scanRes)
			}

		case "face_recognized":
			rawBytes, _ := json.Marshal(msg.Payload)
			var event model.FaceRecognitionEvent
			if err := json.Unmarshal(rawBytes, &event); err == nil {
				profile, _ := deviceMgr.GetFaceProfileByID(userID, event.ProfileID)
				if profile != nil {
					deviceMgr.RecordFaceSeen(userID, event.ProfileID)
					actionDesc, err := deviceMgr.ExecuteFaceAction(userID, *profile)
					if err == nil && actionDesc != "" {
						event.ActionExecuted = actionDesc
						deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Familiar Face Verified: %s (%.1f%%) -> Rule: %s", event.Name, event.Confidence*100, actionDesc), "camera")
						if profile.ActionDeviceID != "" {
							if dev, err := deviceMgr.GetDevice(userID, profile.ActionDeviceID); err == nil {
								eventHub.BroadcastToUser(userID, "device_update", dev)
								_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
									"device_id": dev.ID,
									"gpio_pin":  dev.GPIOPin,
									"action":    "set_state",
									"state":     dev.State,
									"value":     dev.Value,
								})
							}
						}
					} else {
						deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Familiar Face Verified: %s (%.1f%%)", event.Name, event.Confidence*100), "camera")
					}
				}

				// Automatically store face recognition snapshot into RustFS partitioned by date
				if event.Snapshot != "" {
					snap := deviceMgr.AddSnapshot(userID, model.CameraSnapshot{
						DataURL:        event.Snapshot,
						Source:         event.CameraID,
						RecognizedName: event.Name,
					})
					if snap.StorageURL != "" {
						event.Snapshot = snap.StorageURL
					}
				}

				eventHub.BroadcastToUser(userID, "face_recognized", event)
			}
		}
	}

	onEdgeDisconnect := func(userID, hubID string) {
		deviceMgr.RecordEdgeOffline(userID, hubID)
	}

	eventHub = hub.NewHub(onClientMessage, onEdgeMessage, onEdgeDisconnect)
	deviceMgr = service.NewDeviceManager(onDeviceUpdate, onActivity)

	// Initialize SQLite Database with WAL mode
	sqliteDB, err := db.Open("")
	if err != nil {
		log.Printf("[SQLite] Warning: failed to open sqlite database: %v", err)
	} else {
		defer sqliteDB.Close()
		authService.SetDB(sqliteDB)
		deviceMgr.SetDB(sqliteDB)
	}

	// Initialize RustFS Cloud Object Storage client
	storageClient := storage.NewClient(storage.Config{
		Endpoint:  os.Getenv("RUSTFS_ENDPOINT"),
		AccessKey: os.Getenv("RUSTFS_ACCESS_KEY"),
		SecretKey: os.Getenv("RUSTFS_SECRET_KEY"),
		Bucket:    os.Getenv("RUSTFS_BUCKET"),
	})
	deviceMgr.SetStorageClient(storageClient)

	// 2. Setup HTTP & WebSocket Routes
	mux := http.NewServeMux()

	// ---------------- AUTHENTICATION APIS ----------------
	mux.HandleFunc("/api/auth/register", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			Name     string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON request"}`, http.StatusBadRequest)
			return
		}

		u, token, err := authService.Register(req.Email, req.Password, req.Name)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Initialize default tenant hardware devices & scenes
		deviceMgr.InitUserDefaults(u.ID)

		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"token": token,
			"user":  u,
		})
	})

	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}

		var req struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON payload"}`, http.StatusBadRequest)
			return
		}

		u, token, err := authService.Login(req.Email, req.Password)
		if err != nil {
			w.WriteHeader(http.StatusUnauthorized)
			json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}

		// Ensure tenant defaults exist
		deviceMgr.InitUserDefaults(u.ID)

		json.NewEncoder(w).Encode(map[string]interface{}{
			"token": token,
			"user":  u,
		})
	})

	mux.HandleFunc("/api/auth/me", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		u, _ := authService.GetUserByID(claims.UserID)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"user":          u,
			"edge_online":   eventHub.IsEdgeOnline(claims.UserID),
			"system_status": deviceMgr.GetSystemStatus(claims.UserID),
		})
	}))

	// ---------------- DEVICE AUTHORIZATION (RFC 8628 WEB LINK LOGIN) ----------------

	// 1. Request new device code session from Edge CLI
	mux.HandleFunc("/api/auth/device/code", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			Fingerprint string `json:"fingerprint"`
			Hostname    string `json:"hostname"`
			Platform    string `json:"platform"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Fingerprint == "" {
			req.Fingerprint = fmt.Sprintf("dev-%x", time.Now().UnixNano()%0xFFFFFF)
		}

		sess := authService.CreateDeviceCode(req.Fingerprint, req.Hostname, req.Platform)

		scheme := "http"
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			scheme = "https"
		}
		host := r.Host
		if host == "" {
			host = "localhost:" + port
		}
		verifyURL := fmt.Sprintf("%s://%s/device?code=%s", scheme, host, sess.UserCode)

		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"device_code":      sess.DeviceCode,
			"user_code":        sess.UserCode,
			"verification_uri": verifyURL,
			"expires_in":       300,
			"interval":         2,
		})
	})

	// 2. Query device code info for web confirmation UI
	mux.HandleFunc("/api/auth/device/info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		userCode := r.URL.Query().Get("code")
		sess, ok := authService.GetDeviceSessionByUserCode(userCode)
		if !ok {
			http.Error(w, `{"error":"invalid or expired device confirmation code"}`, http.StatusNotFound)
			return
		}

		resp := map[string]interface{}{
			"user_code":   sess.UserCode,
			"fingerprint": sess.Fingerprint,
			"hostname":    sess.Hostname,
			"platform":    sess.Platform,
			"status":      sess.Status,
		}

		// If user is authenticated, check if this fingerprint is already enrolled
		tokenStr := auth.ExtractToken(r)
		if tokenStr != "" {
			if claims, err := authService.ValidateToken(tokenStr); err == nil {
				if existingHub, found := deviceMgr.GetEdgeHubByFingerprint(claims.UserID, sess.Fingerprint); found {
					resp["existing_hub"] = existingHub
				}
			}
		}

		json.NewEncoder(w).Encode(resp)
	})

	// 3. Approve device authorization (User submits chosen Hub Name & Location)
	mux.HandleFunc("/api/auth/device/approve", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}
		claims, _ := auth.GetUserFromContext(r)
		u, ok := authService.GetUserByID(claims.UserID)
		if !ok {
			http.Error(w, `{"error":"user not found"}`, http.StatusUnauthorized)
			return
		}

		var req struct {
			UserCode string `json:"user_code"`
			HubName  string `json:"hub_name"`
			Location string `json:"location"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON request"}`, http.StatusBadRequest)
			return
		}

		sess, ok := authService.GetDeviceSessionByUserCode(req.UserCode)
		if !ok {
			http.Error(w, `{"error":"authorization session expired or invalid"}`, http.StatusBadRequest)
			return
		}

		// Check if hardware already exists for this tenant
		var targetHubID string
		var targetHubName string
		existingHub, exists := deviceMgr.GetEdgeHubByFingerprint(u.ID, sess.Fingerprint)
		if exists {
			targetHubID = existingHub.ID
			if strings.TrimSpace(req.HubName) != "" {
				existingHub.Name = strings.TrimSpace(req.HubName)
			}
			if strings.TrimSpace(req.Location) != "" {
				existingHub.Location = strings.TrimSpace(req.Location)
			}
			existingHub.LastSeen = time.Now()
			_ = deviceMgr.SaveEdgeHub(existingHub)
			targetHubName = existingHub.Name
		} else {
			// Generate new hub ID derived from fingerprint
			targetHubID = fmt.Sprintf("hub-%s", sess.Fingerprint)
			targetHubName = strings.TrimSpace(req.HubName)
			if targetHubName == "" {
				if sess.Hostname != "" {
					targetHubName = sess.Hostname + " Hub"
				} else {
					targetHubName = "Edge Hub"
				}
			}
			loc := strings.TrimSpace(req.Location)
			if loc == "" {
				loc = "Home"
			}
			newHub := &model.HubNode{
				ID:          targetHubID,
				UserID:      u.ID,
				Name:        targetHubName,
				Location:    loc,
				Fingerprint: sess.Fingerprint,
				Hostname:    sess.Hostname,
				Online:      false,
				CreatedAt:   time.Now(),
				LastSeen:    time.Now(),
			}
			_ = deviceMgr.SaveEdgeHub(newHub)
		}

		approvedSess, err := authService.ApproveDeviceSession(req.UserCode, u, targetHubID, targetHubName)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusBadRequest)
			return
		}

		// Broadcast to user's web dashboard so hub appears immediately
		eventHub.BroadcastToUser(u.ID, "hub_updated", map[string]interface{}{
			"id":       targetHubID,
			"name":     targetHubName,
			"location": req.Location,
			"online":   false,
		})

		json.NewEncoder(w).Encode(map[string]interface{}{
			"success":   true,
			"hub_id":    approvedSess.HubID,
			"hub_name":  approvedSess.HubName,
			"user_code": approvedSess.UserCode,
		})
	}))

	// 4. Poll device authorization token (Edge CLI poll loop)
	mux.HandleFunc("/api/auth/device/token", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}
		var req struct {
			DeviceCode string `json:"device_code"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON request"}`, http.StatusBadRequest)
			return
		}

		sess, ok := authService.PollDeviceSession(req.DeviceCode)
		if !ok || sess.Status == "expired" {
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]interface{}{"status": "expired"})
			return
		}

		if sess.Status == "approved" {
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"status":   "approved",
				"token":    sess.Token,
				"hub_id":   sess.HubID,
				"hub_name": sess.HubName,
				"user":     sess.User,
			})
			return
		}

		// Still pending
		w.WriteHeader(http.StatusOK)
		json.NewEncoder(w).Encode(map[string]interface{}{"status": "pending"})
	})

	// 5. Friendly Web Device Link redirect (/device?code=...)
	mux.HandleFunc("/device", func(w http.ResponseWriter, r *http.Request) {
		code := r.URL.Query().Get("code")
		http.Redirect(w, r, "/?device_code="+code, http.StatusFound)
	})

	// ---------------- WEBSOCKET TUNNELS ----------------

	// 1. Client App & Web WebSocket (Authenticated by JWT token)
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		tokenStr := auth.ExtractToken(r)
		claims, err := authService.ValidateToken(tokenStr)
		if err != nil {
			// Fallback: If unauthenticated in local development, use default admin
			claims = &auth.Claims{UserID: "usr-admin-default", Email: "admin@omnihome.local"}
		}

		userID := claims.UserID
		deviceMgr.InitUserDefaults(userID)

		initialState := map[string]interface{}{
			"devices":       deviceMgr.GetAllDevices(userID),
			"telemetry":     deviceMgr.GetTelemetry(userID),
			"scenes":        deviceMgr.GetAllScenes(userID),
			"activities":    deviceMgr.GetActivities(userID, 50),
			"snapshots":     deviceMgr.GetSnapshots(userID),
			"face_profiles": deviceMgr.GetFaceProfiles(userID),
			"cameras":       deviceMgr.GetCameras(userID),
			"hubs":          deviceMgr.GetEdgeHubs(userID),
			"status":        deviceMgr.GetSystemStatus(userID),
			"edge_online":   eventHub.IsEdgeOnline(userID),
		}

		eventHub.HandleClientWebSocket(w, r, userID, initialState)
	})

	// 2. Reverse Edge CLI WebSocket Tunnel (Strictly authenticated by User Token)
	mux.HandleFunc("/ws/edge", func(w http.ResponseWriter, r *http.Request) {
		tokenStr := auth.ExtractToken(r)
		claims, err := authService.ValidateToken(tokenStr)
		if err != nil {
			log.Printf("[EdgeTunnel] Rejected unauthenticated Edge CLI attempt")
			http.Error(w, `{"error":"unauthorized edge connection"}`, http.StatusUnauthorized)
			return
		}

		hubID := r.URL.Query().Get("hub_id")
		if hubID == "" {
			hubID = r.URL.Query().Get("edge_id")
		}
		if hubID == "" {
			hubID = "edge-home-01"
		}
		hubName := r.URL.Query().Get("name")
		if hubName == "" {
			hubName = "Edge Hub (" + hubID + ")"
		}

		deviceMgr.InitUserDefaults(claims.UserID)
		eventHub.HandleEdgeWebSocket(w, r, claims.UserID, hubID, hubName)
	})

	// ---------------- PROTECTED MULTI-TENANT REST APIS ----------------

	// Edge Hubs Management: List, Create, Update, Delete
	mux.HandleFunc("/api/edge/hubs", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		if r.Method == http.MethodPost {
			var hub model.HubNode
			if err := json.NewDecoder(r.Body).Decode(&hub); err != nil {
				http.Error(w, `{"error":"invalid hub payload"}`, http.StatusBadRequest)
				return
			}
			if hub.ID == "" {
				hub.ID = fmt.Sprintf("edge-hub-%d", time.Now().Unix())
			}
			hub.UserID = userID
			hub.CreatedAt = time.Now()
			hub.LastSeen = time.Now()
			if hub.Name == "" {
				hub.Name = "New Edge Hub"
			}
			if err := deviceMgr.SaveEdgeHub(&hub); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			eventHub.BroadcastToUser(userID, "hub_updated", hub)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(hub)
			return
		}

		json.NewEncoder(w).Encode(deviceMgr.GetEdgeHubs(userID))
	}))

	mux.HandleFunc("/api/edge/hubs/", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 4 {
			http.NotFound(w, r)
			return
		}
		hubID := parts[3]

		if r.Method == http.MethodDelete {
			if err := deviceMgr.DeleteEdgeHub(userID, hubID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "hub_deleted", map[string]string{"id": hubID})
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": hubID})
			return
		}

		if r.Method == http.MethodPut || r.Method == http.MethodPatch {
			var hub model.HubNode
			if err := json.NewDecoder(r.Body).Decode(&hub); err != nil {
				http.Error(w, `{"error":"invalid hub payload"}`, http.StatusBadRequest)
				return
			}
			existing, exists := deviceMgr.GetEdgeHub(userID, hubID)
			if exists && existing != nil {
				hub.CreatedAt = existing.CreatedAt
				hub.Online = existing.Online
				hub.LastSeen = existing.LastSeen
				hub.Pins = existing.Pins
				hub.IsMock = existing.IsMock
			}
			hub.ID = hubID
			hub.UserID = userID
			if err := deviceMgr.SaveEdgeHub(&hub); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			eventHub.BroadcastToUser(userID, "hub_updated", hub)
			json.NewEncoder(w).Encode(hub)
			return
		}

		hub, exists := deviceMgr.GetEdgeHub(userID, hubID)
		if !exists || hub == nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(hub)
	}))

	// Devices: List & Create
	mux.HandleFunc("/api/devices", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID
		hubID := r.URL.Query().Get("hub_id")

		if r.Method == http.MethodPost {
			var newDev model.Device
			if err := json.NewDecoder(r.Body).Decode(&newDev); err != nil {
				http.Error(w, `{"error":"invalid device payload"}`, http.StatusBadRequest)
				return
			}
			created, err := deviceMgr.AddDevice(userID, newDev)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			eventHub.BroadcastToUser(userID, "device_added", created)
			_ = eventHub.SendCommandToEdge(userID, created.HubID, "device_added", created)

			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(created)
			return
		}

		json.NewEncoder(w).Encode(deviceMgr.GetDevicesByHub(userID, hubID))
	}))

	// Device Actions: Toggle, State, Delete
	mux.HandleFunc("/api/devices/", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		deviceID := parts[2]

		// PUT /api/devices/{id}
		if len(parts) == 3 && (r.Method == http.MethodPut || r.Method == http.MethodPatch) {
			var updated model.Device
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				http.Error(w, `{"error":"invalid device payload"}`, http.StatusBadRequest)
				return
			}
			dev, err := deviceMgr.UpdateDevice(userID, deviceID, updated)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "device_update", dev)
			_ = eventHub.SendCommandToEdge(userID, dev.HubID, "device_updated", dev)
			json.NewEncoder(w).Encode(dev)
			return
		}

		// DELETE /api/devices/{id}
		if r.Method == http.MethodDelete {
			dev, _ := deviceMgr.GetDevice(userID, deviceID)
			hubTarget := ""
			if dev != nil {
				hubTarget = dev.HubID
			}
			if err := deviceMgr.DeleteDevice(userID, deviceID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "device_deleted", map[string]string{"id": deviceID})
			_ = eventHub.SendCommandToEdge(userID, hubTarget, "device_deleted", map[string]string{"id": deviceID})
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": deviceID})
			return
		}

		// POST /api/devices/{id}/toggle
		if len(parts) >= 4 && parts[3] == "toggle" && r.Method == http.MethodPost {
			dev, err := deviceMgr.ToggleDevice(userID, deviceID)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
				"device_id": deviceID,
				"gpio_pin":  dev.GPIOPin,
				"action":    "toggle",
				"state":     dev.State,
			})
			json.NewEncoder(w).Encode(dev)
			return
		}

		// POST /api/devices/{id}/state
		if len(parts) >= 4 && parts[3] == "state" && r.Method == http.MethodPost {
			var body struct {
				State bool `json:"state"`
				Value int  `json:"value"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, `{"error":"invalid request body"}`, http.StatusBadRequest)
				return
			}
			dev, err := deviceMgr.SetDeviceState(userID, deviceID, body.State, body.Value)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
				"device_id": deviceID,
				"gpio_pin":  dev.GPIOPin,
				"action":    "set_state",
				"state":     body.State,
				"value":     body.Value,
			})
			json.NewEncoder(w).Encode(dev)
			return
		}

		http.NotFound(w, r)
	}))

	// Scenes: List & Create
	mux.HandleFunc("/api/scenes", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		if r.Method == http.MethodPost {
			var newScene model.Scene
			if err := json.NewDecoder(r.Body).Decode(&newScene); err != nil {
				http.Error(w, `{"error":"invalid scene payload"}`, http.StatusBadRequest)
				return
			}
			created, err := deviceMgr.AddScene(userID, newScene)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			eventHub.BroadcastToUser(userID, "scene_added", created)
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(created)
			return
		}

		json.NewEncoder(w).Encode(deviceMgr.GetAllScenes(userID))
	}))

	mux.HandleFunc("/api/scenes/", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		sceneID := parts[2]

		// DELETE /api/scenes/{id}
		if r.Method == http.MethodDelete {
			if err := deviceMgr.DeleteScene(userID, sceneID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "scene_deleted", map[string]string{"id": sceneID})
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": sceneID})
			return
		}

		// PUT /api/scenes/{id}
		if (r.Method == http.MethodPut || r.Method == http.MethodPatch) && len(parts) == 3 {
			var updated model.Scene
			if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
				http.Error(w, `{"error":"invalid scene payload"}`, http.StatusBadRequest)
				return
			}
			sc, err := deviceMgr.UpdateScene(userID, sceneID, updated)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "scene_updated", sc)
			json.NewEncoder(w).Encode(sc)
			return
		}

		// POST /api/scenes/{id}/activate
		if len(parts) >= 4 && parts[3] == "activate" && r.Method == http.MethodPost {
			if err := deviceMgr.ApplyScene(userID, sceneID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "scene_activated", map[string]string{"id": sceneID})
			// Notify all edge hubs to sync devices
			_ = eventHub.SendCommandToEdge(userID, "", "sync_devices", deviceMgr.GetAllDevices(userID))
			json.NewEncoder(w).Encode(map[string]string{"status": "activated", "scene": sceneID})
			return
		}
		http.NotFound(w, r)
	}))

	// Natural Language Directive Processing (Configurable AI API, Zero TTS/STT Dependencies)
	mux.HandleFunc("/api/voice", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		var req struct {
			Prompt string `json:"prompt"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
			return
		}

		settings := deviceMgr.GetSettings(userID)
		devs := deviceMgr.GetAllDevices(userID)
		scenes := deviceMgr.GetAllScenes(userID)

		aiResp := aiService.ProcessDirective(r.Context(), settings, req.Prompt, devs, scenes)

		// Execute any synthesized directives
		for _, dir := range aiResp.DeviceDirectives {
			if dir.Action == "toggle" {
				dev, err := deviceMgr.ToggleDevice(userID, dir.DeviceID)
				if err == nil {
					_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
						"device_id": dir.DeviceID,
						"gpio_pin":  dev.GPIOPin,
						"action":    "toggle",
						"state":     dev.State,
					})
				}
			} else {
				dev, err := deviceMgr.SetDeviceState(userID, dir.DeviceID, dir.State, dir.Value)
				if err == nil {
					_ = eventHub.SendCommandToEdge(userID, dev.HubID, "execute_action", map[string]interface{}{
						"device_id": dir.DeviceID,
						"gpio_pin":  dev.GPIOPin,
						"action":    "set_state",
						"state":     dir.State,
						"value":     dir.Value,
					})
				}
			}
		}

		deviceMgr.LogActivity(userID, "assistant", fmt.Sprintf("Directive: \"%s\" -> %s", req.Prompt, aiResp.SpeechReply), "cloud-ai")
		json.NewEncoder(w).Encode(aiResp)
	}))

	// Kokoro-82M Voice Catalog
	mux.HandleFunc("/api/voice/voices", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		tokenStr := auth.ExtractToken(r)
		userID := "usr-admin-default"
		if claims, err := authService.ValidateToken(tokenStr); err == nil && claims != nil {
			userID = claims.UserID
		}
		settings := deviceMgr.GetSettings(userID)
		json.NewEncoder(w).Encode(map[string]interface{}{
			"current_voice": settings.TTSVoice,
			"endpoint":      settings.TTSEndpoint,
			"model":         settings.TTSModel,
			"speed":         settings.TTSSpeed,
			"voices":        ai.AvailableKokoroVoices(),
		})
	})

	// Kokoro-82M Text-to-Speech Audio Stream
	mux.HandleFunc("/api/voice/tts", func(w http.ResponseWriter, r *http.Request) {
		tokenStr := auth.ExtractToken(r)
		userID := "usr-admin-default"
		if claims, err := authService.ValidateToken(tokenStr); err == nil && claims != nil {
			userID = claims.UserID
		}
		settings := deviceMgr.GetSettings(userID)

		var req struct {
			Text     string  `json:"text"`
			Voice    string  `json:"voice"`
			Speed    float64 `json:"speed"`
			Endpoint string  `json:"endpoint"`
		}

		if r.Method == http.MethodGet {
			req.Text = r.URL.Query().Get("text")
			req.Voice = r.URL.Query().Get("voice")
			req.Endpoint = r.URL.Query().Get("endpoint")
			if sp := r.URL.Query().Get("speed"); sp != "" {
				if sVal, err := strconv.ParseFloat(sp, 64); err == nil {
					req.Speed = sVal
				}
			}
		} else {
			_ = json.NewDecoder(r.Body).Decode(&req)
		}

		if strings.TrimSpace(req.Text) == "" {
			http.Error(w, `{"error":"text parameter is required"}`, http.StatusBadRequest)
			return
		}

		voice := req.Voice
		if voice == "" {
			voice = settings.TTSVoice
		}
		endpoint := req.Endpoint
		if endpoint == "" {
			endpoint = settings.TTSEndpoint
		}
		speed := req.Speed
		if speed <= 0 {
			speed = settings.TTSSpeed
		}

		audioData, contentType, err := aiService.SynthesizeSpeech(r.Context(), endpoint, settings.TTSModel, voice, req.Text, speed)
		if err != nil {
			log.Printf("[TTS] Kokoro-82M synthesis error: %v", err)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"error":    err.Error(),
				"fallback": "browser",
			})
			return
		}

		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(audioData)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(audioData)
	})

	// Local Faster-Whisper Speech-to-Text Transcription Proxy
	mux.HandleFunc("/api/voice/transcribe", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST method required"}`, http.StatusMethodNotAllowed)
			return
		}

		err := r.ParseMultipartForm(32 << 20) // 32MB max
		if err != nil {
			http.Error(w, `{"error":"failed to parse multipart audio"}`, http.StatusBadRequest)
			return
		}

		file, handler, err := r.FormFile("file")
		if err != nil {
			http.Error(w, `{"error":"file upload field is required"}`, http.StatusBadRequest)
			return
		}
		defer file.Close()

		// Prepare multipart request to Python whisper server on 127.0.0.1:8880
		bodyBuf := &bytes.Buffer{}
		writer := multipart.NewWriter(bodyBuf)
		part, err := writer.CreateFormFile("file", handler.Filename)
		if err != nil {
			http.Error(w, `{"error":"failed to construct forward form"}`, http.StatusInternalServerError)
			return
		}
		if _, err := io.Copy(part, file); err != nil {
			http.Error(w, `{"error":"failed to buffer audio stream"}`, http.StatusInternalServerError)
			return
		}
		_ = writer.WriteField("model", "whisper-tiny")
		writer.Close()

		whisperURL := "http://127.0.0.1:8880/v1/audio/transcriptions"
		req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, whisperURL, bodyBuf)
		if err != nil {
			http.Error(w, `{"error":"failed to create upstream whisper request"}`, http.StatusInternalServerError)
			return
		}
		req.Header.Set("Content-Type", writer.FormDataContentType())

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			log.Printf("[Whisper-STT] Upstream error: %v", err)
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]interface{}{
				"error": fmt.Sprintf("Whisper server unreachable on port 8880: %v", err),
			})
			return
		}
		defer resp.Body.Close()

		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})

	// Telemetry
	mux.HandleFunc("/api/telemetry", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		json.NewEncoder(w).Encode(deviceMgr.GetTelemetry(claims.UserID))
	}))

	// System Status
	mux.HandleFunc("/api/status", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		json.NewEncoder(w).Encode(deviceMgr.GetSystemStatus(claims.UserID))
	}))

	// Settings (Configure AI and hardware params)
	mux.HandleFunc("/api/settings", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		if r.Method == http.MethodPost {
			var raw map[string]interface{}
			if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
				http.Error(w, `{"error":"invalid JSON"}`, http.StatusBadRequest)
				return
			}
			var s model.Settings
			rawBytes, _ := json.Marshal(raw)
			_ = json.Unmarshal(rawBytes, &s)
			if v, ok := raw["ollama_host"].(string); ok && v != "" {
				s.AIAPIUrl = v
			}
			if v, ok := raw["gemma_model"].(string); ok && v != "" {
				s.AIModel = v
			}
			if v, ok := raw["auto_speech_reply"].(bool); ok {
				s.AutoSpeechReply = v
			}
			deviceMgr.UpdateSettings(userID, s)
			curSettings := deviceMgr.GetSettings(userID)
			_ = eventHub.SendCommandToEdge(userID, "", "sync_settings", curSettings)
			eventHub.BroadcastToUser(userID, "settings_updated", curSettings)
			json.NewEncoder(w).Encode(map[string]string{"status": "saved"})
			return
		}
		json.NewEncoder(w).Encode(deviceMgr.GetSettings(userID))
	}))

	// Activity Ledger
	mux.HandleFunc("/api/activities", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		if r.Method == http.MethodDelete {
			deviceMgr.ClearActivities(claims.UserID)
			json.NewEncoder(w).Encode(map[string]string{"status": "cleared"})
			return
		}
		json.NewEncoder(w).Encode(deviceMgr.GetActivities(claims.UserID, 80))
	}))

	// Camera & Vision
	mux.HandleFunc("/api/camera/scan", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)

		// Dispatch live biometric scan command to edge device hardware if online
		if eventHub.IsEdgeOnline(claims.UserID) {
			_ = eventHub.SendCommandToEdge(claims.UserID, "", "camera_scan", map[string]interface{}{
				"subject": claims.Email,
			})
		}

		// Retrieve actual enrolled face profiles for this user
		profiles := deviceMgr.GetFaceProfiles(claims.UserID)
		settings := deviceMgr.GetSettings(claims.UserID)
		threshold := settings.BiometricThreshold
		if threshold <= 0 {
			threshold = 0.85
		}

		var res model.BiometricScanResult
		if len(profiles) > 0 {
			target := profiles[0]
			conf := target.Confidence
			if conf <= 0 {
				conf = 0.985
			}
			res = model.BiometricScanResult{
				Success:    true,
				Subject:    target.Name,
				Confidence: conf,
				Threshold:  threshold,
				Timestamp:  time.Now(),
				CameraID:   "CAM-01",
			}

			actionDesc, _ := deviceMgr.ExecuteFaceAction(claims.UserID, target)
			deviceMgr.RecordFaceSeen(claims.UserID, target.ID)

			logMsg := fmt.Sprintf("Biometric match confirmed for %s (%.1f%%)", target.Name, conf*100)
			if actionDesc != "" {
				logMsg += fmt.Sprintf(" • Action: %s", actionDesc)
			}
			deviceMgr.LogActivity(claims.UserID, "security", logMsg, "camera")

			eventHub.BroadcastToUser(claims.UserID, "face_detected", model.FaceRecognitionEvent{
				ProfileID:      target.ID,
				Name:           target.Name,
				Confidence:     conf,
				CameraID:       "CAM-01",
				ActionExecuted: actionDesc,
				Timestamp:      time.Now(),
			})
		} else {
			res = model.BiometricScanResult{
				Success:    false,
				Subject:    "Unregistered Subject",
				Confidence: 0.45,
				Threshold:  threshold,
				Timestamp:  time.Now(),
				CameraID:   "CAM-01",
			}
			deviceMgr.LogActivity(claims.UserID, "security", "Biometric scan executed: No enrolled face profile matched at CAM-01", "camera")
		}

		eventHub.BroadcastToUser(claims.UserID, "camera_scan", res)
		json.NewEncoder(w).Encode(res)
	}))

	mux.HandleFunc("/api/camera/snapshot", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		var snap model.CameraSnapshot
		_ = json.NewDecoder(r.Body).Decode(&snap)

		// Dispatch snapshot capture command to edge hardware if online
		if eventHub.IsEdgeOnline(claims.UserID) {
			_ = eventHub.SendCommandToEdge(claims.UserID, "", "camera_snapshot", map[string]interface{}{})
		}

		saved := deviceMgr.AddSnapshot(claims.UserID, snap)
		eventHub.BroadcastToUser(claims.UserID, "camera_snapshot", saved)
		json.NewEncoder(w).Encode(saved)
	}))

	mux.HandleFunc("/api/camera/snapshots", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		json.NewEncoder(w).Encode(deviceMgr.GetSnapshots(claims.UserID))
	}))

	// Live MJPEG Video Stream
	mux.HandleFunc("/api/camera/stream", func(w http.ResponseWriter, r *http.Request) {
		tokenStr := auth.ExtractToken(r)
		claims, err := authService.ValidateToken(tokenStr)
		userID := "usr-admin-default"
		if err == nil && claims != nil {
			userID = claims.UserID
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "Streaming unsupported", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=frame")
		w.Header().Set("Cache-Control", "no-cache, private, no-transform")
		w.Header().Set("Connection", "close")

		camID := r.URL.Query().Get("camera_id")
		streamKey := userID
		if camID != "" {
			streamKey = userID + "/" + camID
		}

		frameChan := make(chan []byte, 10)
		frameBroadcaster.register(streamKey, frameChan)
		defer frameBroadcaster.unregister(streamKey, frameChan)

		// Send initial frame if available
		initFrame := frameBroadcaster.getLatest(streamKey)
		if len(initFrame) == 0 {
			initFrame = frameBroadcaster.getLatest(userID)
		}
		if len(initFrame) > 0 {
			fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(initFrame))
			w.Write(initFrame)
			fmt.Fprintf(w, "\r\n")
			flusher.Flush()
		}

		ctx := r.Context()
		for {
			select {
			case <-ctx.Done():
				return
			case frameBytes, ok := <-frameChan:
				if !ok {
					return
				}
				fmt.Fprintf(w, "--frame\r\nContent-Type: image/jpeg\r\nContent-Length: %d\r\n\r\n", len(frameBytes))
				w.Write(frameBytes)
				fmt.Fprintf(w, "\r\n")
				flusher.Flush()
			}
		}
	})

	// Video Recordings List & Upload
	mux.HandleFunc("/api/camera/recordings", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		if r.Method == http.MethodPost {
			// Upload a new event clip
			var videoBytes []byte
			var duration float64
			var triggerReason = "human_detected"
			var cameraID = "pi-edge"
			var recognizedName string

			ct := r.Header.Get("Content-Type")
			if strings.Contains(ct, "multipart/form-data") {
				file, _, err := r.FormFile("video")
				if err == nil {
					defer file.Close()
					videoBytes, _ = io.ReadAll(file)
					if durStr := r.FormValue("duration"); durStr != "" {
						duration, _ = strconv.ParseFloat(durStr, 64)
					}
					if tr := r.FormValue("trigger_reason"); tr != "" {
						triggerReason = tr
					}
					if cam := r.FormValue("camera_id"); cam != "" {
						cameraID = cam
					}
					if rn := r.FormValue("recognized_name"); rn != "" {
						recognizedName = rn
					}
				}
			} else {
				videoBytes, _ = io.ReadAll(r.Body)
				duration, _ = strconv.ParseFloat(r.URL.Query().Get("duration"), 64)
				triggerReason = r.URL.Query().Get("trigger_reason")
				if triggerReason == "" {
					triggerReason = "human_detected"
				}
				cameraID = r.URL.Query().Get("camera_id")
				if cameraID == "" {
					cameraID = "pi-edge"
				}
				recognizedName = r.URL.Query().Get("recognized_name")
			}

			if len(videoBytes) == 0 {
				http.Error(w, `{"error":"video data empty"}`, http.StatusBadRequest)
				return
			}

			rec := model.VideoRecording{
				UserID:          userID,
				Timestamp:       time.Now(),
				DurationSeconds: duration,
				CameraID:        cameraID,
				TriggerReason:   triggerReason,
				RecognizedName:  recognizedName,
			}
			saved, err := deviceMgr.SaveRecording(userID, rec, videoBytes)
			if err != nil {
				http.Error(w, fmt.Sprintf(`{"error":"%s"}`, err.Error()), http.StatusInternalServerError)
				return
			}

			deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Event Video Clip Saved: %.1fs (%s)", saved.DurationSeconds, saved.TriggerReason), "camera")
			eventHub.BroadcastToUser(userID, "camera_recording", saved)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(saved)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(deviceMgr.GetRecordings(userID))
	}))

	// Video Recording Stream & Delete
	mux.HandleFunc("/api/camera/recordings/", func(w http.ResponseWriter, r *http.Request) {
		tokenStr := auth.ExtractToken(r)
		userID := "usr-admin-default"
		if claims, err := authService.ValidateToken(tokenStr); err == nil && claims != nil {
			userID = claims.UserID
		}

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 4 {
			http.NotFound(w, r)
			return
		}
		recID := parts[3]

		if r.Method == http.MethodDelete {
			if err := deviceMgr.DeleteRecording(userID, recID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "recording_deleted", map[string]string{"id": recID})
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": recID})
			return
		}

		rec, err := deviceMgr.GetRecordingByID(userID, recID)
		if err != nil || rec.FilePath == "" {
			http.NotFound(w, r)
			return
		}

		w.Header().Set("Content-Type", "video/mp4")
		http.ServeFile(w, r, rec.FilePath)
	})

	// Face Profiles & Recognition Rules
	mux.HandleFunc("/api/camera/profiles", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		if r.Method == http.MethodPost {
			var prof model.FaceProfile
			if err := json.NewDecoder(r.Body).Decode(&prof); err != nil {
				http.Error(w, `{"error":"invalid JSON profile payload"}`, http.StatusBadRequest)
				return
			}
			saved := deviceMgr.AddFaceProfile(userID, prof)
			eventHub.BroadcastToUser(userID, "face_profile_updated", saved)
			_ = eventHub.SendCommandToEdge(userID, "", "sync_face_profiles", deviceMgr.GetFaceProfiles(userID))
			deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Enrolled face profile for '%s' (%s)", saved.Name, saved.Role), "camera")
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(saved)
			return
		}

		json.NewEncoder(w).Encode(deviceMgr.GetFaceProfiles(userID))
	}))

	mux.HandleFunc("/api/camera/profiles/", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) >= 4 && r.Method == http.MethodDelete {
			profileID := parts[3]
			if err := deviceMgr.DeleteFaceProfile(userID, profileID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "face_profile_deleted", map[string]string{"id": profileID})
			_ = eventHub.SendCommandToEdge(userID, "", "sync_face_profiles", deviceMgr.GetFaceProfiles(userID))
			deviceMgr.LogActivity(userID, "security", fmt.Sprintf("Removed face profile '%s'", profileID), "camera")
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": profileID})
			return
		}
		http.NotFound(w, r)
	}))

	// Multi-Camera Inventory Management
	mux.HandleFunc("/api/cameras", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID
		hubID := r.URL.Query().Get("hub_id")

		if r.Method == http.MethodPost {
			var cam model.Camera
			if err := json.NewDecoder(r.Body).Decode(&cam); err != nil {
				http.Error(w, `{"error":"invalid camera payload"}`, http.StatusBadRequest)
				return
			}
			saved := deviceMgr.SaveCamera(userID, cam)
			eventHub.BroadcastToUser(userID, "camera_updated", saved)
			targetHub := saved.HubID
			if targetHub == "" {
				targetHub = "all"
			}
			_ = eventHub.SendCommandToEdge(userID, targetHub, "sync_cameras", deviceMgr.GetCamerasByHub(userID, targetHub))
			w.WriteHeader(http.StatusCreated)
			json.NewEncoder(w).Encode(saved)
			return
		}

		json.NewEncoder(w).Encode(deviceMgr.GetCamerasByHub(userID, hubID))
	}))

	mux.HandleFunc("/api/cameras/", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		userID := claims.UserID

		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) < 3 {
			http.NotFound(w, r)
			return
		}
		camID := parts[2]

		if r.Method == http.MethodDelete {
			cam, _ := deviceMgr.GetCamera(userID, camID)
			targetHub := ""
			if cam != nil {
				targetHub = cam.HubID
			}
			if err := deviceMgr.DeleteCamera(userID, camID); err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			eventHub.BroadcastToUser(userID, "camera_deleted", map[string]string{"id": camID})
			_ = eventHub.SendCommandToEdge(userID, targetHub, "sync_cameras", deviceMgr.GetCamerasByHub(userID, targetHub))
			json.NewEncoder(w).Encode(map[string]string{"status": "deleted", "id": camID})
			return
		}

		if r.Method == http.MethodPut || r.Method == http.MethodPatch {
			var cam model.Camera
			if err := json.NewDecoder(r.Body).Decode(&cam); err != nil {
				http.Error(w, `{"error":"invalid camera payload"}`, http.StatusBadRequest)
				return
			}
			cam.ID = camID
			saved := deviceMgr.SaveCamera(userID, cam)
			eventHub.BroadcastToUser(userID, "camera_updated", saved)
			targetHub := saved.HubID
			if targetHub == "" {
				targetHub = "all"
			}
			_ = eventHub.SendCommandToEdge(userID, targetHub, "sync_cameras", deviceMgr.GetCamerasByHub(userID, targetHub))
			json.NewEncoder(w).Encode(saved)
			return
		}

		cam, err := deviceMgr.GetCamera(userID, camID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(cam)
	}))

	// ---------------- RUSTFS CLOUD OBJECT STORAGE APIS (STRICT MULTI-TENANT ISOLATION) ----------------

	// GET /api/storage/files?type=faces&date=2026-10-13
	mux.HandleFunc("/api/storage/files", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		category := r.URL.Query().Get("type")
		if category == "" {
			category = "faces"
		}
		dateVal := r.URL.Query().Get("date")

		objects, err := storageClient.ListUserObjectsByDate(r.Context(), claims.UserID, category, dateVal)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"failed to list files: %v"}`, err), http.StatusInternalServerError)
			return
		}
		if objects == nil {
			objects = []storage.StoredObjectInfo{}
		}
		json.NewEncoder(w).Encode(objects)
	}))

	// GET /api/storage/dates?type=faces|activities
	mux.HandleFunc("/api/storage/dates", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		category := r.URL.Query().Get("type")
		if category == "" {
			category = "faces"
		}

		dates, err := storageClient.ListAvailableDates(r.Context(), claims.UserID, category)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"failed to list dates: %v"}`, err), http.StatusInternalServerError)
			return
		}
		if dates == nil {
			dates = []string{}
		}
		json.NewEncoder(w).Encode(dates)
	}))

	// GET /api/storage/file?path=users/<userID>/...
	mux.HandleFunc("/api/storage/file", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		claims, _ := auth.GetUserFromContext(r)
		path := r.URL.Query().Get("path")
		if path == "" {
			http.Error(w, `{"error":"missing path parameter"}`, http.StatusBadRequest)
			return
		}

		// STRICT MULTI-TENANT AUTHORIZATION:
		// Verifies path starts with users/<claims.UserID>/
		rc, contentType, size, err := storageClient.GetUserObject(r.Context(), claims.UserID, path)
		if err != nil {
			if errors.Is(err, storage.ErrAccessDenied) {
				http.Error(w, `{"error":"Forbidden: you do not have permission to access another user's files"}`, http.StatusForbidden)
				return
			}
			http.Error(w, `{"error":"file not found in storage"}`, http.StatusNotFound)
			return
		}
		defer rc.Close()

		w.Header().Set("Content-Type", contentType)
		if size > 0 {
			w.Header().Set("Content-Length", fmt.Sprintf("%d", size))
		}
		w.Header().Set("Cache-Control", "private, max-age=86400")
		io.Copy(w, rc)
	}))

	// GET /api/storage/activities?date=YYYY-MM-DD
	mux.HandleFunc("/api/storage/activities", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		claims, _ := auth.GetUserFromContext(r)
		dateVal := r.URL.Query().Get("date")
		if dateVal == "" {
			http.Error(w, `{"error":"date parameter required (YYYY-MM-DD)"}`, http.StatusBadRequest)
			return
		}

		data, err := storageClient.GetArchivedActivities(r.Context(), claims.UserID, dateVal)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"no archived activities found for date: %s"}`, dateVal), http.StatusNotFound)
			return
		}
		w.Write(data)
	}))

	// POST /api/storage/archive-activities (Manual or scheduled trigger)
	mux.HandleFunc("/api/storage/archive-activities", authService.Middleware(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodPost {
			http.Error(w, `{"error":"POST required"}`, http.StatusMethodNotAllowed)
			return
		}

		cutoffHours := 24
		if q := r.URL.Query().Get("hours"); q != "" {
			var h int
			if _, err := fmt.Sscanf(q, "%d", &h); err == nil && h >= 0 {
				cutoffHours = h
			}
		}

		counts, err := deviceMgr.ArchiveActivitiesOlderThan(time.Duration(cutoffHours) * time.Hour)
		if err != nil {
			http.Error(w, fmt.Sprintf(`{"error":"%v"}`, err), http.StatusInternalServerError)
			return
		}

		json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "archived",
			"cutoff":   fmt.Sprintf("%dh", cutoffHours),
			"archived": counts,
		})
	}))

	// Healthcheck
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{
			"status":  "healthy",
			"cloud":   "omnihome-saas",
			"version": "2.4.0",
		})
	})

	// Static Web Assets / Dashboard
	subFS, err := fs.Sub(webFiles, "web")
	if err == nil {
		fileServer := http.FileServer(http.FS(subFS))
		mux.Handle("/", fileServer)
	}

	server := &http.Server{
		Addr:         ":" + port,
		Handler:      mux,
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	log.Printf("==========================================================")
	log.Printf(" OmniHome Cloud Platform 2.4.0 (Multi-Tenant & Anti-MITM)")
	log.Printf(" Listening on http://0.0.0.0:%s", port)
	log.Printf(" Edge Tunnel: ws://0.0.0.0:%s/ws/edge?token=<token>", port)
	log.Printf("==========================================================")

	if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("Server error: %v", err)
	}
}
