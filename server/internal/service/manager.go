package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/starfreck/omnihome-server/internal/db"
	"github.com/starfreck/omnihome-server/internal/model"
	"github.com/starfreck/omnihome-server/internal/storage"
)

type StoredManagerState struct {
	Devices      map[string]map[string]*model.Device     `json:"devices"`
	Scenes       map[string]map[string]model.Scene       `json:"scenes"`
	Settings     map[string]model.Settings               `json:"settings"`
	FaceProfiles map[string]map[string]model.FaceProfile `json:"face_profiles"`
	Cameras      map[string]map[string]model.Camera      `json:"cameras,omitempty"`
}

// DeviceManager coordinates multi-tenant device states, edge hardware channels, and telemetry.
type DeviceManager struct {
	// UserID -> DeviceID -> Device
	devices map[string]map[string]*model.Device

	// UserID -> SceneID -> Scene
	scenes map[string]map[string]model.Scene

	// UserID -> Telemetry
	telemetry map[string]model.Telemetry

	// UserID -> Settings
	settings map[string]model.Settings

	// UserID -> CameraID -> Camera
	cameras map[string]map[string]model.Camera

	// UserID -> []ActivityItem
	activities map[string][]model.ActivityItem

	// UserID -> []CameraSnapshot
	snapshots map[string][]model.CameraSnapshot

	// UserID -> []VideoRecording
	recordings map[string][]model.VideoRecording

	// UserID -> ProfileID -> FaceProfile
	faceProfiles map[string]map[string]model.FaceProfile

	// UserID -> HubID -> HubNode
	hubNodes map[string]map[string]*model.HubNode

	database      *db.DB
	storageClient *storage.Client
	dataDir       string
	startTime     time.Time
	mu            sync.RWMutex
	onUpdate      func(userID string, device *model.Device)
	onActivity    func(userID string, item *model.ActivityItem)
	stopChan      chan struct{}
}

// NewDeviceManager initializes the multi-tenant manager.
func NewDeviceManager(
	onUpdate func(userID string, device *model.Device),
	onActivity func(userID string, item *model.ActivityItem),
) *DeviceManager {
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		dataDir = ".omnihome-data"
	}
	_ = os.MkdirAll(dataDir, 0700)

	dm := &DeviceManager{
		devices:      make(map[string]map[string]*model.Device),
		scenes:       make(map[string]map[string]model.Scene),
		telemetry:    make(map[string]model.Telemetry),
		settings:     make(map[string]model.Settings),
		activities:   make(map[string][]model.ActivityItem),
		snapshots:    make(map[string][]model.CameraSnapshot),
		recordings:   make(map[string][]model.VideoRecording),
		faceProfiles: make(map[string]map[string]model.FaceProfile),
		cameras:      make(map[string]map[string]model.Camera),
		hubNodes:     make(map[string]map[string]*model.HubNode),
		dataDir:      dataDir,
		startTime:    time.Now(),
		onUpdate:     onUpdate,
		onActivity:   onActivity,
		stopChan:     make(chan struct{}),
	}

	loaded := dm.loadFromDisk()
	if !loaded || len(dm.devices) == 0 {
		// Seed default administrator tenant
		dm.InitUserDefaults("usr-admin-default")
	}

	go dm.telemetryWorker()
	go dm.activityArchiveWorker()
	return dm
}

func (dm *DeviceManager) persistToDisk() {
	if dm.dataDir == "" {
		return
	}
	st := StoredManagerState{
		Devices:      dm.devices,
		Scenes:       dm.scenes,
		Settings:     dm.settings,
		FaceProfiles: dm.faceProfiles,
		Cameras:      dm.cameras,
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	targetFile := filepath.Join(dm.dataDir, "state.json")
	tmpFile := targetFile + ".tmp"
	if err := os.WriteFile(tmpFile, data, 0600); err == nil {
		_ = os.Rename(tmpFile, targetFile)
	}
}

func (dm *DeviceManager) loadFromDisk() bool {
	if dm.dataDir == "" {
		return false
	}
	targetFile := filepath.Join(dm.dataDir, "state.json")
	data, err := os.ReadFile(targetFile)
	if err != nil {
		return false
	}
	var st StoredManagerState
	if err := json.Unmarshal(data, &st); err != nil {
		return false
	}
	if st.Devices != nil {
		dm.devices = st.Devices
	}
	if st.Scenes != nil {
		dm.scenes = st.Scenes
	}
	if st.Settings != nil {
		dm.settings = st.Settings
	}
	if st.FaceProfiles != nil {
		dm.faceProfiles = st.FaceProfiles
	}
	if st.Cameras != nil {
		dm.cameras = st.Cameras
	}
	return len(dm.devices) > 0
}

// SetStorageClient assigns the RustFS object storage client.
func (dm *DeviceManager) SetStorageClient(sc *storage.Client) {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	dm.storageClient = sc
}

// GetStorageClient returns the configured storage client.
func (dm *DeviceManager) GetStorageClient() *storage.Client {
	dm.mu.RLock()
	defer dm.mu.RUnlock()
	return dm.storageClient
}

// InitUserDefaults populates initial sample devices and presets for a new tenant.
func (dm *DeviceManager) InitUserDefaults(userID string) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if _, exists := dm.devices[userID]; exists {
		return
	}
	defer dm.persistToDisk()

	dm.devices[userID] = make(map[string]*model.Device)
	dm.scenes[userID] = make(map[string]model.Scene)
	dm.activities[userID] = make([]model.ActivityItem, 0)
	dm.snapshots[userID] = make([]model.CameraSnapshot, 0)
	dm.recordings[userID] = make([]model.VideoRecording, 0)
	dm.hubNodes[userID] = make(map[string]*model.HubNode)

	now := time.Now()
	defaultHub := &model.HubNode{
		ID:        "edge-home-01",
		UserID:    userID,
		Name:      "Home Hub",
		Location:  "Main Residence",
		Online:    false,
		LastSeen:  now,
		Pins:      []int{17, 27, 22, 23, 24, 25},
		IsMock:    true,
		Hostname:  "pi-home",
		CreatedAt: now,
	}
	dm.hubNodes[userID]["edge-home-01"] = defaultHub

	dm.settings[userID] = model.Settings{
		HubName:              "OmniHome Edge Controller",
		AIProvider:           "local",
		CameraSource:         "CSI Camera 01 (/dev/video0)",
		BiometricThreshold:   0.85,
		TelemetryInterval:    4,
		AutoSpeechReply:      true,
		TTSProvider:          "kokoro",
		TTSVoice:             "af_heart",
		TTSEndpoint:          "http://127.0.0.1:8880/v1/audio/speech",
		TTSModel:             "kokoro",
		TTSSpeed:             1.0,
		EdgeVideoRecording:   false,
		RecordingClipSeconds: 8,
		ServerVisionEnabled:  true,
	}

	defaults := []*model.Device{
		{
			ID:          "device-1",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Living Room Light",
			Type:        model.TypeRelay,
			Room:        "Living Room",
			State:       true,
			Value:       100,
			GPIOPin:     17,
			PowerWatts:  45.0,
			Icon:        "💡",
			LastUpdated: now,
		},
		{
			ID:          "device-2",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Ceiling Fan",
			Type:        model.TypeFan,
			Room:        "Living Room",
			State:       true,
			Value:       60,
			GPIOPin:     27,
			PowerWatts:  55.0,
			Icon:        "🌀",
			LastUpdated: now,
		},
		{
			ID:          "device-3",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Smart Television",
			Type:        model.TypeRelay,
			Room:        "Living Room",
			State:       false,
			Value:       0,
			GPIOPin:     22,
			PowerWatts:  120.0,
			Icon:        "📺",
			LastUpdated: now,
		},
		{
			ID:          "device-4",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Air Conditioner",
			Type:        model.TypeRelay,
			Room:        "Bedroom",
			State:       false,
			Value:       0,
			GPIOPin:     23,
			PowerWatts:  850.0,
			Icon:        "❄️",
			LastUpdated: now,
		},
		{
			ID:          "device-5",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Ambient Accent Strip",
			Type:        model.TypeDimmer,
			Room:        "Living Room",
			State:       true,
			Value:       75,
			GPIOPin:     24,
			PowerWatts:  14.0,
			Icon:        "🌈",
			LastUpdated: now,
		},
		{
			ID:          "device-6",
			UserID:      userID,
			HubID:       "edge-home-01",
			Name:        "Front Door Lock",
			Type:        model.TypeLock,
			Room:        "Security",
			State:       true, // Locked
			Value:       100,
			GPIOPin:     25,
			PowerWatts:  2.5,
			Icon:        "🔒",
			LastUpdated: now,
		},
	}

	for _, d := range defaults {
		dm.devices[userID][d.ID] = d
	}

	dm.scenes[userID]["all_on"] = model.Scene{
		ID:          "all_on",
		UserID:      userID,
		Name:        "All On",
		Icon:        "☀️",
		Description: "Turn on all lights and climate",
		Actions: map[string]bool{
			"device-1": true,
			"device-2": true,
			"device-3": true,
			"device-4": true,
			"device-5": true,
		},
	}

	dm.scenes[userID]["all_off"] = model.Scene{
		ID:          "all_off",
		UserID:      userID,
		Name:        "All Off",
		Icon:        "🌙",
		Description: "Turn off all active appliances",
		Actions: map[string]bool{
			"device-1": false,
			"device-2": false,
			"device-3": false,
			"device-4": false,
			"device-5": false,
		},
	}

	dm.scenes[userID]["movie_night"] = model.Scene{
		ID:          "movie_night",
		UserID:      userID,
		Name:        "Cinema Mode",
		Icon:        "🎬",
		Description: "Dim lights, activate TV and ambient strip",
		Actions: map[string]bool{
			"device-1": false,
			"device-2": true,
			"device-3": true,
			"device-4": false,
			"device-5": true,
		},
	}

	dm.scenes[userID]["secure_perimeter"] = model.Scene{
		ID:          "secure_perimeter",
		UserID:      userID,
		Name:        "Secure Perimeter",
		Icon:        "🛡️",
		Description: "Lock front deadbolt and arm perimeter cameras",
		Actions: map[string]bool{
			"device-1": false,
			"device-3": false,
			"device-6": true,
		},
	}

	dm.telemetry[userID] = model.Telemetry{
		UserID:      userID,
		Temperature: 22.4,
		Humidity:    48.0,
		TotalWatts:  181.5,
		CPUUsage:    4.8,
		MemoryUsage: 22.5,
		CPUTemp:     38.5,
		ActiveCount: 4,
		TotalCount:  6,
		Timestamp:   time.Now(),
	}

	dm.activities[userID] = append(dm.activities[userID], model.ActivityItem{
		ID:        fmt.Sprintf("act-%d", time.Now().UnixNano()),
		UserID:    userID,
		Timestamp: time.Now(),
		Category:  "system",
		Message:   "Cloud tenant initialized. Awaiting Edge CLI connection.",
		Source:    "cloud",
	})

	if _, ok := dm.faceProfiles[userID]; !ok {
		dm.faceProfiles[userID] = make(map[string]model.FaceProfile)
	}

	if _, ok := dm.cameras[userID]; !ok {
		dm.cameras[userID] = make(map[string]model.Camera)
	}
	defaultCam := model.Camera{
		ID:            "cam-front-door",
		UserID:        userID,
		HubID:         "edge-home-01",
		Name:          "Front Entrance Camera",
		Room:          "Entrance",
		Source:        "/dev/video0",
		Enabled:       true,
		FaceDetection: true,
		Recording:     false,
		CreatedAt:     now,
	}
	dm.cameras[userID][defaultCam.ID] = defaultCam
}

// SetDB links SQLite database, loads existing records or migrates in-memory records.
func (dm *DeviceManager) SetDB(d *db.DB) {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	dm.database = d
	if d == nil {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	users, err := d.GetAllUsers(ctx)
	if err != nil {
		return
	}

	for _, u := range users {
		uid := u.ID

		// 1. Devices
		devs, err := d.GetDevices(ctx, uid)
		if err == nil && len(devs) > 0 {
			if _, ok := dm.devices[uid]; !ok {
				dm.devices[uid] = make(map[string]*model.Device)
			}
			for _, dev := range devs {
				dm.devices[uid][dev.ID] = dev
			}
		} else if userDevs, ok := dm.devices[uid]; ok {
			for _, dev := range userDevs {
				_ = d.SaveDevice(ctx, dev)
			}
		}

		// 2. Scenes
		scenes, err := d.GetScenes(ctx, uid)
		if err == nil && len(scenes) > 0 {
			if _, ok := dm.scenes[uid]; !ok {
				dm.scenes[uid] = make(map[string]model.Scene)
			}
			for _, scn := range scenes {
				dm.scenes[uid][scn.ID] = scn
			}
		} else if userScenes, ok := dm.scenes[uid]; ok {
			for _, scn := range userScenes {
				_ = d.SaveScene(ctx, &scn)
			}
		}

		// 3. Settings
		stg, err := d.GetSettings(ctx, uid)
		if err == nil && stg != nil {
			dm.settings[uid] = *stg
		} else if currentStg, ok := dm.settings[uid]; ok {
			_ = d.SaveSettings(ctx, uid, currentStg)
		}

		// 4. Cameras
		cams, err := d.GetCameras(ctx, uid)
		if err == nil && len(cams) > 0 {
			if _, ok := dm.cameras[uid]; !ok {
				dm.cameras[uid] = make(map[string]model.Camera)
			}
			for _, c := range cams {
				dm.cameras[uid][c.ID] = c
			}
		} else if userCams, ok := dm.cameras[uid]; ok {
			for _, c := range userCams {
				_ = d.SaveCamera(ctx, &c)
			}
		}

		// 5. Face Profiles
		profiles, err := d.GetFaceProfiles(ctx, uid)
		if err == nil && len(profiles) > 0 {
			if _, ok := dm.faceProfiles[uid]; !ok {
				dm.faceProfiles[uid] = make(map[string]model.FaceProfile)
			}
			for _, p := range profiles {
				dm.faceProfiles[uid][p.ID] = p
			}
		} else if userProfiles, ok := dm.faceProfiles[uid]; ok {
			for _, p := range userProfiles {
				_ = d.SaveFaceProfile(ctx, p)
			}
		}

		// 6. Recordings
		recs, err := d.GetRecordings(ctx, uid, 50)
		if err == nil && len(recs) > 0 {
			dm.recordings[uid] = recs
		}

		// 7. Edge Hubs
		hubs, err := d.GetEdgeHubs(ctx, uid)
		if err == nil && len(hubs) > 0 {
			if _, ok := dm.hubNodes[uid]; !ok {
				dm.hubNodes[uid] = make(map[string]*model.HubNode)
			}
			for _, h := range hubs {
				dm.hubNodes[uid][h.ID] = h
			}
		} else if userHubs, ok := dm.hubNodes[uid]; ok && len(userHubs) > 0 {
			for _, h := range userHubs {
				_ = d.SaveEdgeHub(ctx, h)
			}
		} else {
			// Ensure default Home Hub exists
			if _, ok := dm.hubNodes[uid]; !ok {
				dm.hubNodes[uid] = make(map[string]*model.HubNode)
			}
			defaultHub := &model.HubNode{
				ID:        "edge-home-01",
				UserID:    uid,
				Name:      "Home Hub",
				Location:  "Main Residence",
				Online:    false,
				LastSeen:  time.Now(),
				Pins:      []int{17, 27, 22, 23, 24, 25},
				IsMock:    true,
				Hostname:  "pi-home",
				CreatedAt: time.Now(),
			}
			dm.hubNodes[uid]["edge-home-01"] = defaultHub
			_ = d.SaveEdgeHub(ctx, defaultHub)
		}
	}
}

// GetCameras returns all configured cameras for a user.
func (dm *DeviceManager) GetCameras(userID string) []model.Camera {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	cams, ok := dm.cameras[userID]
	if !ok {
		return []model.Camera{}
	}

	list := make([]model.Camera, 0, len(cams))
	for _, c := range cams {
		list = append(list, c)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list
}

// GetCamera retrieves a single camera by ID.
func (dm *DeviceManager) GetCamera(userID, camID string) (*model.Camera, error) {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userCams, ok := dm.cameras[userID]
	if !ok {
		return nil, fmt.Errorf("camera not found")
	}
	cam, ok := userCams[camID]
	if !ok {
		return nil, fmt.Errorf("camera not found")
	}
	cpy := cam
	return &cpy, nil
}

// SaveCamera creates or updates a camera configuration and persists to SQLite.
func (dm *DeviceManager) SaveCamera(userID string, cam model.Camera) model.Camera {
	dm.mu.Lock()
	if _, ok := dm.cameras[userID]; !ok {
		dm.cameras[userID] = make(map[string]model.Camera)
	}
	if cam.ID == "" {
		cam.ID = fmt.Sprintf("cam-%d", time.Now().UnixNano()%1000000)
	}
	cam.UserID = userID
	if cam.CreatedAt.IsZero() {
		cam.CreatedAt = time.Now()
	}
	dm.cameras[userID][cam.ID] = cam
	cpy := cam
	dbRef := dm.database
	dm.mu.Unlock()
	dm.persistToDisk()

	if dbRef != nil {
		go func(c model.Camera) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = dbRef.SaveCamera(ctx, &c)
		}(cpy)
	}

	dm.LogActivity(userID, "security", fmt.Sprintf("Camera configured: %s (%s)", cpy.Name, cpy.Room), "cloud")
	return cpy
}

// DeleteCamera removes a camera configuration and deletes from SQLite.
func (dm *DeviceManager) DeleteCamera(userID, camID string) error {
	dm.mu.Lock()
	userCams, ok := dm.cameras[userID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("camera not found")
	}
	cam, ok := userCams[camID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("camera not found")
	}
	delete(userCams, camID)
	dbRef := dm.database
	dm.mu.Unlock()
	dm.persistToDisk()

	if dbRef != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = dbRef.DeleteCamera(ctx, userID, camID)
		}()
	}

	dm.LogActivity(userID, "security", fmt.Sprintf("Camera deleted: %s", cam.Name), "cloud")
	return nil
}

// GetAllDevices returns all devices belonging to a user.
func (dm *DeviceManager) GetAllDevices(userID string) []*model.Device {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userDevs, ok := dm.devices[userID]
	if !ok {
		return []*model.Device{}
	}

	list := make([]*model.Device, 0, len(userDevs))
	for _, d := range userDevs {
		cpy := *d
		list = append(list, &cpy)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list
}

// GetDevice retrieves a device ensuring ownership.
func (dm *DeviceManager) GetDevice(userID, deviceID string) (*model.Device, error) {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userDevs, ok := dm.devices[userID]
	if !ok {
		return nil, fmt.Errorf("device not found")
	}

	d, ok := userDevs[deviceID]
	if !ok {
		return nil, fmt.Errorf("device not found")
	}

	cpy := *d
	return &cpy, nil
}

// ToggleDevice flips a device state.
func (dm *DeviceManager) ToggleDevice(userID, deviceID string) (*model.Device, error) {
	dm.mu.Lock()
	userDevs, ok := dm.devices[userID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d, ok := userDevs[deviceID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d.State = !d.State
	d.LastUpdated = time.Now()
	cpy := *d
	dm.mu.Unlock()

	action := "turned ON"
	if !cpy.State {
		action = "turned OFF"
	}
	if cpy.Type == model.TypeLock {
		if cpy.State {
			action = "locked (secured)"
		} else {
			action = "unlocked"
		}
	}

	dm.LogActivity(userID, "hardware", fmt.Sprintf("%s %s", cpy.Name, action), "cloud")

	if dm.onUpdate != nil {
		dm.onUpdate(userID, &cpy)
	}

	return &cpy, nil
}

// SetDeviceState sets a specific state and optional slider value.
func (dm *DeviceManager) SetDeviceState(userID, deviceID string, state bool, val int) (*model.Device, error) {
	dm.mu.Lock()
	userDevs, ok := dm.devices[userID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d, ok := userDevs[deviceID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d.State = state
	if val >= 0 {
		d.Value = val
	}
	d.LastUpdated = time.Now()
	cpy := *d
	dm.mu.Unlock()
	dm.persistToDisk()

	if val >= 0 {
		dm.LogActivity(userID, "hardware", fmt.Sprintf("%s adjusted to %d%% (%v)", cpy.Name, cpy.Value, cpy.State), "cloud")
	} else {
		action := "turned ON"
		if !cpy.State {
			action = "turned OFF"
		}
		dm.LogActivity(userID, "hardware", fmt.Sprintf("%s %s", cpy.Name, action), "cloud")
	}

	if dm.onUpdate != nil {
		dm.onUpdate(userID, &cpy)
	}

	return &cpy, nil
}

// AddDevice registers a new device scoped to a user.
func (dm *DeviceManager) AddDevice(userID string, d model.Device) (*model.Device, error) {
	dm.mu.Lock()
	if _, ok := dm.devices[userID]; !ok {
		dm.devices[userID] = make(map[string]*model.Device)
	}

	if d.ID == "" {
		d.ID = fmt.Sprintf("device-%d", time.Now().UnixNano()%100000)
	}
	d.UserID = userID

	if d.Icon == "" {
		switch d.Type {
		case model.TypeFan:
			d.Icon = "🌀"
		case model.TypeDimmer:
			d.Icon = "🎛️"
		case model.TypeLock:
			d.Icon = "🔒"
		default:
			d.Icon = "💡"
		}
	}
	if d.Value == 0 && d.Type == model.TypeDimmer {
		d.Value = 50
	} else if d.Value == 0 && d.Type == model.TypeFan {
		d.Value = 50
	}
	d.LastUpdated = time.Now()
	dm.devices[userID][d.ID] = &d
	cpy := d
	dm.mu.Unlock()
	dm.persistToDisk()

	if dm.onUpdate != nil {
		dm.onUpdate(userID, &cpy)
	}

	dm.LogActivity(userID, "hardware", fmt.Sprintf("New device enrolled: %s (%s, Pin %d)", cpy.Name, cpy.Room, cpy.GPIOPin), "cloud")
	return &cpy, nil
}

// UpdateDevice updates an existing device's metadata.
func (dm *DeviceManager) UpdateDevice(userID, deviceID string, updated model.Device) (*model.Device, error) {
	dm.mu.Lock()
	userDevs, ok := dm.devices[userID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d, ok := userDevs[deviceID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("device not found")
	}

	d.Name = updated.Name
	d.Room = updated.Room
	d.Type = updated.Type
	d.GPIOPin = updated.GPIOPin
	d.PowerWatts = updated.PowerWatts
	d.LastUpdated = time.Now()
	cpy := *d
	dm.mu.Unlock()
	dm.persistToDisk()

	if dm.onUpdate != nil {
		dm.onUpdate(userID, &cpy)
	}

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Device updated: %s (%s)", cpy.Name, cpy.Room), "cloud")
	return &cpy, nil
}

// DeleteDevice removes a device ensuring ownership.
func (dm *DeviceManager) DeleteDevice(userID, deviceID string) error {
	dm.mu.Lock()
	userDevs, ok := dm.devices[userID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("device not found")
	}

	d, ok := userDevs[deviceID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("device not found")
	}
	devName := d.Name
	delete(userDevs, deviceID)
	dm.mu.Unlock()
	dm.persistToDisk()

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Device deleted: %s (%s)", devName, deviceID), "cloud")
	return nil
}

// GetAllScenes returns all automation presets for a user.
func (dm *DeviceManager) GetAllScenes(userID string) []model.Scene {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userScenes, ok := dm.scenes[userID]
	if !ok {
		return []model.Scene{}
	}

	list := make([]model.Scene, 0, len(userScenes))
	for _, sc := range userScenes {
		list = append(list, sc)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list
}

// ApplyScene triggers atomic preset activations.
func (dm *DeviceManager) ApplyScene(userID, sceneID string) error {
	dm.mu.RLock()
	userScenes, ok := dm.scenes[userID]
	if !ok {
		dm.mu.RUnlock()
		return fmt.Errorf("scene not found")
	}

	scene, ok := userScenes[sceneID]
	dm.mu.RUnlock()
	if !ok {
		return fmt.Errorf("scene %s not found", sceneID)
	}

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Scene activated: '%s' (%s)", scene.Name, scene.Description), "cloud")

	for devID, targetState := range scene.Actions {
		dm.SetDeviceState(userID, devID, targetState, -1)
	}
	return nil
}

// AddScene registers a new automation preset for a user.
func (dm *DeviceManager) AddScene(userID string, sc model.Scene) (*model.Scene, error) {
	dm.mu.Lock()
	if _, ok := dm.scenes[userID]; !ok {
		dm.scenes[userID] = make(map[string]model.Scene)
	}

	if sc.ID == "" {
		sc.ID = fmt.Sprintf("scene-%d", time.Now().UnixNano()%100000)
	}
	sc.UserID = userID
	if sc.Icon == "" {
		sc.Icon = "⚡"
	}
	if sc.Actions == nil {
		sc.Actions = make(map[string]bool)
	}

	dm.scenes[userID][sc.ID] = sc
	cpy := sc
	dm.mu.Unlock()
	dm.persistToDisk()

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Scene created: '%s' (%s)", cpy.Name, cpy.ID), "cloud")
	return &cpy, nil
}

// UpdateScene updates an existing automation preset.
func (dm *DeviceManager) UpdateScene(userID, sceneID string, updated model.Scene) (*model.Scene, error) {
	dm.mu.Lock()
	userScenes, ok := dm.scenes[userID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("scene not found")
	}

	sc, ok := userScenes[sceneID]
	if !ok {
		dm.mu.Unlock()
		return nil, fmt.Errorf("scene not found")
	}

	if updated.Name != "" {
		sc.Name = updated.Name
	}
	if updated.Description != "" {
		sc.Description = updated.Description
	}
	if updated.Icon != "" {
		sc.Icon = updated.Icon
	}
	if updated.Actions != nil {
		sc.Actions = updated.Actions
	}

	dm.scenes[userID][sceneID] = sc
	cpy := sc
	dm.mu.Unlock()
	dm.persistToDisk()

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Scene updated: '%s'", cpy.Name), "cloud")
	return &cpy, nil
}

// DeleteScene removes an automation preset.
func (dm *DeviceManager) DeleteScene(userID, sceneID string) error {
	dm.mu.Lock()
	userScenes, ok := dm.scenes[userID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("scene not found")
	}

	sc, ok := userScenes[sceneID]
	if !ok {
		dm.mu.Unlock()
		return fmt.Errorf("scene not found")
	}

	delete(dm.scenes[userID], sceneID)
	sceneName := sc.Name
	dm.mu.Unlock()
	dm.persistToDisk()

	dm.LogActivity(userID, "hardware", fmt.Sprintf("Scene deleted: '%s' (%s)", sceneName, sceneID), "cloud")
	return nil
}

// GetTelemetry aggregates current energy, temperature, and hardware metrics.
func (dm *DeviceManager) GetTelemetry(userID string) model.Telemetry {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	t, ok := dm.telemetry[userID]
	if !ok {
		return model.Telemetry{
			UserID:      userID,
			Temperature: 22.0,
			Humidity:    45.0,
			TotalWatts:  0,
			ActiveCount: 0,
			TotalCount:  0,
			Timestamp:   time.Now(),
		}
	}

	var totalWatts float64
	active := 0
	total := 0
	if userDevs, exists := dm.devices[userID]; exists {
		total = len(userDevs)
		for _, d := range userDevs {
			if d.State {
				totalWatts += d.PowerWatts
				active++
			}
		}
	}

	t.TotalWatts = totalWatts
	t.ActiveCount = active
	t.TotalCount = total
	return t
}

// UpdateTelemetryFromEdge ingests live telemetry sent by the user's Edge CLI.
func (dm *DeviceManager) UpdateTelemetryFromEdge(userID string, tel model.Telemetry) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	tel.UserID = userID
	dm.telemetry[userID] = tel

	// Update node heartbeat
	if userHubs, exists := dm.hubNodes[userID]; exists {
		hubID := tel.HubID
		if hubID != "" {
			if node, ok := userHubs[hubID]; ok {
				node.Online = true
				node.LastSeen = time.Now()
			}
		} else {
			for _, node := range userHubs {
				node.Online = true
				node.LastSeen = time.Now()
			}
		}
	}
}

// RecordEdgeOnline tracks an edge hardware CLI establishing its tunnel.
func (dm *DeviceManager) RecordEdgeOnline(userID, hubID, name, location string, isMock bool, pins []int) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if _, exists := dm.hubNodes[userID]; !exists {
		dm.hubNodes[userID] = make(map[string]*model.HubNode)
	}

	node, exists := dm.hubNodes[userID][hubID]
	if !exists {
		nodeName := name
		if nodeName == "" {
			nodeName = fmt.Sprintf("Edge Hub (%s)", hubID)
		}
		node = &model.HubNode{
			ID:        hubID,
			UserID:    userID,
			Name:      nodeName,
			Location:  location,
			CreatedAt: time.Now(),
		}
		dm.hubNodes[userID][hubID] = node
	} else {
		if name != "" {
			node.Name = name
		}
		if location != "" {
			node.Location = location
		}
	}

	node.Online = true
	node.LastSeen = time.Now()
	node.Pins = pins
	node.IsMock = isMock

	if dm.database != nil {
		_ = dm.database.SaveEdgeHub(context.Background(), node)
	}

	dm.activities[userID] = append(dm.activities[userID], model.ActivityItem{
		ID:        fmt.Sprintf("act-%d", time.Now().UnixNano()),
		UserID:    userID,
		Timestamp: time.Now(),
		Category:  "hardware",
		Message:   fmt.Sprintf("Edge hardware CLI connected (Hub: %s, Name: %s, Mock: %v)", hubID, node.Name, isMock),
		Source:    "edge-cli",
	})
}

// RecordEdgeOffline tracks an edge hardware CLI disconnecting.
func (dm *DeviceManager) RecordEdgeOffline(userID, hubID string) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	hubName := hubID
	if userHubs, exists := dm.hubNodes[userID]; exists {
		if node, ok := userHubs[hubID]; ok {
			node.Online = false
			node.LastSeen = time.Now()
			hubName = node.Name
			if dm.database != nil {
				_ = dm.database.SaveEdgeHub(context.Background(), node)
			}
		}
	}

	dm.activities[userID] = append(dm.activities[userID], model.ActivityItem{
		ID:        fmt.Sprintf("act-%d", time.Now().UnixNano()),
		UserID:    userID,
		Timestamp: time.Now(),
		Category:  "system",
		Message:   fmt.Sprintf("Edge Hub \"%s\" (%s) disconnected. Reverting to cloud cached state.", hubName, hubID),
		Source:    "cloud",
	})
}

// IsEdgeOnline returns whether any edge CLI is currently connected.
func (dm *DeviceManager) IsEdgeOnline(userID string) bool {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	if userHubs, ok := dm.hubNodes[userID]; ok {
		for _, node := range userHubs {
			if node.Online {
				return true
			}
		}
	}
	return false
}

// GetEdgeHubs returns all edge hubs for a user.
func (dm *DeviceManager) GetEdgeHubs(userID string) []model.HubNode {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userHubs, ok := dm.hubNodes[userID]
	if !ok {
		return []model.HubNode{}
	}

	list := make([]model.HubNode, 0, len(userHubs))
	for _, h := range userHubs {
		list = append(list, *h)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list
}

// GetEdgeHub retrieves a single Edge Hub.
func (dm *DeviceManager) GetEdgeHub(userID, hubID string) (*model.HubNode, bool) {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	if userHubs, ok := dm.hubNodes[userID]; ok {
		if h, exists := userHubs[hubID]; exists {
			return h, true
		}
	}
	return nil, false
}

// GetEdgeHubByFingerprint looks up a hub by its physical hardware fingerprint.
func (dm *DeviceManager) GetEdgeHubByFingerprint(userID, fingerprint string) (*model.HubNode, bool) {
	if fingerprint == "" {
		return nil, false
	}
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	if userHubs, ok := dm.hubNodes[userID]; ok {
		for _, h := range userHubs {
			if h.Fingerprint == fingerprint {
				return h, true
			}
		}
	}
	return nil, false
}

// SaveEdgeHub registers or updates an Edge Hub.
func (dm *DeviceManager) SaveEdgeHub(h *model.HubNode) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if _, exists := dm.hubNodes[h.UserID]; !exists {
		dm.hubNodes[h.UserID] = make(map[string]*model.HubNode)
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now()
	}
	if h.LastSeen.IsZero() {
		h.LastSeen = time.Now()
	}
	dm.hubNodes[h.UserID][h.ID] = h

	if dm.database != nil {
		return dm.database.SaveEdgeHub(context.Background(), h)
	}
	return nil
}

// DeleteEdgeHub deletes an edge hub.
func (dm *DeviceManager) DeleteEdgeHub(userID, hubID string) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if userHubs, ok := dm.hubNodes[userID]; ok {
		delete(userHubs, hubID)
	}

	if dm.database != nil {
		return dm.database.DeleteEdgeHub(context.Background(), userID, hubID)
	}
	return nil
}

// GetDevicesByHub returns devices belonging to a user filtered by edge hub ID.
func (dm *DeviceManager) GetDevicesByHub(userID, hubID string) []*model.Device {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userDevs, ok := dm.devices[userID]
	if !ok {
		return []*model.Device{}
	}

	list := make([]*model.Device, 0, len(userDevs))
	for _, d := range userDevs {
		if hubID == "" || hubID == "all" || d.HubID == hubID || (d.HubID == "" && hubID == "edge-home-01") {
			cpy := *d
			list = append(list, &cpy)
		}
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].ID < list[j].ID
	})
	return list
}

// GetCamerasByHub returns configured cameras for a user filtered by hubID.
func (dm *DeviceManager) GetCamerasByHub(userID, hubID string) []model.Camera {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	cams, ok := dm.cameras[userID]
	if !ok {
		return []model.Camera{}
	}

	list := make([]model.Camera, 0, len(cams))
	for _, c := range cams {
		if hubID == "" || hubID == "all" || c.HubID == hubID || (c.HubID == "" && hubID == "edge-home-01") {
			list = append(list, c)
		}
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list
}

// GetSystemStatus returns multi-tenant health information.
func (dm *DeviceManager) GetSystemStatus(userID string) model.SystemStatus {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userDevs := dm.devices[userID]
	active := 0
	for _, d := range userDevs {
		if d.State {
			active++
		}
	}

	edgeOnline := false
	if userHubs, exists := dm.hubNodes[userID]; exists {
		for _, node := range userHubs {
			if node.Online {
				edgeOnline = true
				break
			}
		}
	}

	hubName := "OmniHome Cloud"
	if s, exists := dm.settings[userID]; exists && s.HubName != "" {
		hubName = s.HubName
	}

	uptime := int64(time.Since(dm.startTime).Seconds())
	return model.SystemStatus{
		Status:        "online",
		Version:       "2.4.0-cloud",
		UptimeSeconds: uptime,
		Gateway:       hubName,
		DevicesCount:  len(userDevs),
		ActiveRelays:  active,
		EdgeConnected: edgeOnline,
		Timestamp:     time.Now(),
	}
}

// GetSettings retrieves a user's cloud settings.
func (dm *DeviceManager) GetSettings(userID string) model.Settings {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	if s, exists := dm.settings[userID]; exists {
		return s
	}
	return model.Settings{
		HubName:            "OmniHome Cloud",
		AIProvider:         "local",
		TTSProvider:        "kokoro",
		TTSVoice:           "af_heart",
		TTSEndpoint:        "http://127.0.0.1:8880/v1/audio/speech",
		TTSModel:           "kokoro",
		TTSSpeed:           1.0,
		AutoSpeechReply:    true,
	}
}

// UpdateSettings stores user-configured AI and gateway parameters.
func (dm *DeviceManager) UpdateSettings(userID string, s model.Settings) {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	defer dm.persistToDisk()

	current, exists := dm.settings[userID]
	if !exists {
		current = model.Settings{
			HubName:            "OmniHome Edge Controller",
			AIProvider:         "local",
			CameraSource:       "CSI Camera 01 (/dev/video0)",
			BiometricThreshold: 0.85,
			TelemetryInterval:  4,
			AutoSpeechReply:    true,
			TTSProvider:        "kokoro",
			TTSVoice:           "af_heart",
			TTSEndpoint:        "http://127.0.0.1:8880/v1/audio/speech",
			TTSModel:           "kokoro",
			TTSSpeed:           1.0,
		}
	}

	if s.HubName != "" {
		current.HubName = s.HubName
	}
	if s.AIProvider != "" {
		current.AIProvider = s.AIProvider
	}
	if s.AIAPIUrl != "" {
		current.AIAPIUrl = s.AIAPIUrl
	}
	if s.AIAPIKey != "" {
		current.AIAPIKey = s.AIAPIKey
	}
	if s.AIModel != "" {
		current.AIModel = s.AIModel
	}
	if s.CameraSource != "" {
		current.CameraSource = s.CameraSource
	}
	if s.BiometricThreshold > 0 {
		current.BiometricThreshold = s.BiometricThreshold
	}
	if s.TelemetryInterval > 0 {
		current.TelemetryInterval = s.TelemetryInterval
	}
	current.AutoSpeechReply = s.AutoSpeechReply
	if s.TTSProvider != "" {
		current.TTSProvider = s.TTSProvider
	}
	if s.TTSVoice != "" {
		current.TTSVoice = s.TTSVoice
	}
	if s.TTSEndpoint != "" {
		current.TTSEndpoint = s.TTSEndpoint
	}
	if s.TTSModel != "" {
		current.TTSModel = s.TTSModel
	}
	if s.TTSSpeed > 0 {
		current.TTSSpeed = s.TTSSpeed
	}
	current.EdgeVideoRecording = s.EdgeVideoRecording
	if s.RecordingClipSeconds > 0 {
		current.RecordingClipSeconds = s.RecordingClipSeconds
	} else if current.RecordingClipSeconds == 0 {
		current.RecordingClipSeconds = 8
	}
	current.ServerVisionEnabled = s.ServerVisionEnabled

	dm.settings[userID] = current
}

// GetActivities returns the audit activity ledger for a tenant.
func (dm *DeviceManager) GetActivities(userID string, limit int) []model.ActivityItem {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	acts, ok := dm.activities[userID]
	if !ok {
		return []model.ActivityItem{}
	}

	if limit <= 0 || limit > len(acts) {
		limit = len(acts)
	}

	res := make([]model.ActivityItem, limit)
	copy(res, acts[len(acts)-limit:])

	// Return most recent first
	for i, j := 0, len(res)-1; i < j; i, j = i+1, j-1 {
		res[i], res[j] = res[j], res[i]
	}
	return res
}

// LogActivity appends an activity record for a user.
func (dm *DeviceManager) LogActivity(userID, category, message, source string) model.ActivityItem {
	dm.mu.Lock()
	if _, exists := dm.activities[userID]; !exists {
		dm.activities[userID] = make([]model.ActivityItem, 0)
	}

	item := model.ActivityItem{
		ID:        fmt.Sprintf("act-%d", time.Now().UnixNano()),
		UserID:    userID,
		Timestamp: time.Now(),
		Category:  category,
		Message:   message,
		Source:    source,
	}

	dm.activities[userID] = append(dm.activities[userID], item)
	if len(dm.activities[userID]) > 150 {
		dm.activities[userID] = dm.activities[userID][len(dm.activities[userID])-150:]
	}
	cb := dm.onActivity
	dm.mu.Unlock()

	if cb != nil {
		cb(userID, &item)
	}
	return item
}

// ClearActivities empties the audit ledger for a user.
func (dm *DeviceManager) ClearActivities(userID string) {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	dm.activities[userID] = make([]model.ActivityItem, 0)
}

// GetSnapshots returns surveillance snapshots for a user.
func (dm *DeviceManager) GetSnapshots(userID string) []model.CameraSnapshot {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	snaps, ok := dm.snapshots[userID]
	if !ok {
		return []model.CameraSnapshot{}
	}
	res := make([]model.CameraSnapshot, len(snaps))
	copy(res, snaps)
	return res
}

// AddSnapshot stores a snapshot for a user.
func (dm *DeviceManager) AddSnapshot(userID string, snap model.CameraSnapshot) model.CameraSnapshot {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	snap.ID = fmt.Sprintf("snap-%d", time.Now().UnixNano())
	snap.UserID = userID
	snap.Timestamp = time.Now()

	// Upload to RustFS object storage partitioned by date
	if snap.DataURL != "" && dm.storageClient != nil {
		raw := snap.DataURL
		if strings.Contains(raw, ",") {
			raw = strings.SplitN(raw, ",", 2)[1]
		}
		if rawBytes, err := base64.StdEncoding.DecodeString(raw); err == nil && len(rawBytes) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			storagePath, errUpload := dm.storageClient.UploadFaceSnapshot(ctx, userID, snap.ID, rawBytes, snap.Timestamp)
			cancel()
			if errUpload == nil {
				snap.StoragePath = storagePath
				snap.StorageURL = fmt.Sprintf("/api/storage/file?path=%s", storagePath)
			}
		}
	}

	if _, exists := dm.snapshots[userID]; !exists {
		dm.snapshots[userID] = make([]model.CameraSnapshot, 0)
	}

	dm.snapshots[userID] = append(dm.snapshots[userID], snap)
	if len(dm.snapshots[userID]) > 30 {
		dm.snapshots[userID] = dm.snapshots[userID][len(dm.snapshots[userID])-30:]
	}
	return snap
}

// SaveRecording writes an uploaded event video clip to disk and registers it in the manager.
func (dm *DeviceManager) SaveRecording(userID string, rec model.VideoRecording, data []byte) (*model.VideoRecording, error) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	recDir := filepath.Join(dm.dataDir, "recordings", userID)
	_ = os.MkdirAll(recDir, 0755)

	if rec.ID == "" {
		rec.ID = fmt.Sprintf("rec-%d", time.Now().UnixNano()/1e6)
	}
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now()
	}

	fileName := fmt.Sprintf("%s.mp4", rec.ID)
	fullPath := filepath.Join(recDir, fileName)

	if len(data) > 0 {
		if err := os.WriteFile(fullPath, data, 0644); err != nil {
			return nil, fmt.Errorf("failed to save recording to disk: %w", err)
		}
		rec.FilePath = fullPath
		rec.FileSize = int64(len(data))
	}
	rec.FileURL = fmt.Sprintf("/api/camera/recordings/%s/stream", rec.ID)

	if _, exists := dm.recordings[userID]; !exists {
		dm.recordings[userID] = make([]model.VideoRecording, 0)
	}
	dm.recordings[userID] = append([]model.VideoRecording{rec}, dm.recordings[userID]...)
	// Keep last 50 recordings
	if len(dm.recordings[userID]) > 50 {
		old := dm.recordings[userID][50:]
		dm.recordings[userID] = dm.recordings[userID][:50]
		for _, o := range old {
			if o.FilePath != "" {
				_ = os.Remove(o.FilePath)
			}
		}
	}
	return &rec, nil
}

// GetRecordings returns recorded event clips for a tenant.
func (dm *DeviceManager) GetRecordings(userID string) []model.VideoRecording {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	recs, ok := dm.recordings[userID]
	if !ok {
		return []model.VideoRecording{}
	}
	res := make([]model.VideoRecording, len(recs))
	copy(res, recs)
	return res
}

// GetRecordingByID retrieves a specific recording metadata.
func (dm *DeviceManager) GetRecordingByID(userID, recID string) (*model.VideoRecording, error) {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	recs, ok := dm.recordings[userID]
	if !ok {
		return nil, fmt.Errorf("recording not found")
	}
	for _, r := range recs {
		if r.ID == recID {
			copied := r
			return &copied, nil
		}
	}
	return nil, fmt.Errorf("recording not found")
}

// DeleteRecording removes a recording from memory and disk.
func (dm *DeviceManager) DeleteRecording(userID, recID string) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	recs, ok := dm.recordings[userID]
	if !ok {
		return fmt.Errorf("recording not found")
	}

	newRecs := make([]model.VideoRecording, 0, len(recs))
	var target *model.VideoRecording
	for _, r := range recs {
		if r.ID == recID {
			target = &r
		} else {
			newRecs = append(newRecs, r)
		}
	}

	if target == nil {
		return fmt.Errorf("recording not found")
	}

	dm.recordings[userID] = newRecs
	if target.FilePath != "" {
		_ = os.Remove(target.FilePath)
	}
	return nil
}

func (dm *DeviceManager) telemetryWorker() {
	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-dm.stopChan:
			return
		case <-ticker.C:
			dm.mu.Lock()
			// Only simulate ambient fluctuations if edge CLI is not actively reporting
			for userID, tel := range dm.telemetry {
				hasOnline := false
				if userHubs, ok := dm.hubNodes[userID]; ok {
					for _, node := range userHubs {
						if node.Online {
							hasOnline = true
							break
						}
					}
				}
				if !hasOnline {
					tel.Temperature = 22.4 + (rand.Float64()*0.4 - 0.2)
					tel.Humidity = 48.0 + (rand.Float64()*0.8 - 0.4)
					tel.CPUUsage = 3.5 + rand.Float64()*4.0
					tel.MemoryUsage = 21.0
					tel.CPUTemp = 38.0 + (rand.Float64()*1.0 - 0.5)
					tel.Timestamp = time.Now()
					dm.telemetry[userID] = tel
				}
			}
			dm.mu.Unlock()
		}
	}
}

// Close gracefully terminates background goroutines.
func (dm *DeviceManager) Close() {
	select {
	case <-dm.stopChan:
	default:
		close(dm.stopChan)
	}
}

// GetFaceProfiles returns all enrolled face profiles for a user.
func (dm *DeviceManager) GetFaceProfiles(userID string) []model.FaceProfile {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userProfiles, ok := dm.faceProfiles[userID]
	if !ok {
		return []model.FaceProfile{}
	}

	list := make([]model.FaceProfile, 0, len(userProfiles))
	for _, p := range userProfiles {
		list = append(list, p)
	}

	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.Before(list[j].CreatedAt)
	})
	return list
}

// GetFaceProfileByID returns a single profile by ID.
func (dm *DeviceManager) GetFaceProfileByID(userID, profileID string) (*model.FaceProfile, error) {
	dm.mu.RLock()
	defer dm.mu.RUnlock()

	userProfiles, ok := dm.faceProfiles[userID]
	if !ok {
		return nil, fmt.Errorf("profile not found")
	}
	p, ok := userProfiles[profileID]
	if !ok {
		return nil, fmt.Errorf("profile not found")
	}
	cpy := p
	return &cpy, nil
}

// AddFaceProfile stores a newly enrolled face profile.
func (dm *DeviceManager) AddFaceProfile(userID string, profile model.FaceProfile) model.FaceProfile {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	defer dm.persistToDisk()

	if _, ok := dm.faceProfiles[userID]; !ok {
		dm.faceProfiles[userID] = make(map[string]model.FaceProfile)
	}

	if profile.ID == "" {
		profile.ID = fmt.Sprintf("prof-%d", time.Now().UnixNano())
	}
	profile.UserID = userID
	profile.CreatedAt = time.Now()
	if profile.CooldownSec <= 0 {
		profile.CooldownSec = 30
	}

	// Upload enrolled avatar photo to RustFS
	if profile.PhotoURL != "" && dm.storageClient != nil && strings.HasPrefix(profile.PhotoURL, "data:") {
		raw := profile.PhotoURL
		if strings.Contains(raw, ",") {
			raw = strings.SplitN(raw, ",", 2)[1]
		}
		if rawBytes, err := base64.StdEncoding.DecodeString(raw); err == nil && len(rawBytes) > 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			storagePath, errUpload := dm.storageClient.UploadProfilePhoto(ctx, userID, profile.ID, rawBytes, profile.CreatedAt)
			cancel()
			if errUpload == nil {
				profile.PhotoURL = fmt.Sprintf("/api/storage/file?path=%s", storagePath)
			}
		}
	}

	dm.faceProfiles[userID][profile.ID] = profile
	return profile
}

// DeleteFaceProfile removes an enrolled profile.
func (dm *DeviceManager) DeleteFaceProfile(userID, profileID string) error {
	dm.mu.Lock()
	defer dm.mu.Unlock()
	defer dm.persistToDisk()

	userProfiles, ok := dm.faceProfiles[userID]
	if !ok {
		return fmt.Errorf("profile not found")
	}
	if _, ok := userProfiles[profileID]; !ok {
		return fmt.Errorf("profile not found")
	}
	delete(userProfiles, profileID)
	return nil
}

// RecordFaceSeen updates the LastSeen timestamp on a profile.
func (dm *DeviceManager) RecordFaceSeen(userID, profileID string) *model.FaceProfile {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	userProfiles, ok := dm.faceProfiles[userID]
	if !ok {
		return nil
	}
	p, ok := userProfiles[profileID]
	if !ok {
		return nil
	}
	now := time.Now()
	p.LastSeen = &now
	dm.faceProfiles[userID][profileID] = p
	cpy := p
	return &cpy
}

// ExecuteFaceAction triggers the automated device or scene rule associated with an enrolled face profile.
func (dm *DeviceManager) ExecuteFaceAction(userID string, profile model.FaceProfile) (string, error) {
	switch profile.ActionType {
	case "turn_on":
		if profile.ActionDeviceID != "" {
			dev, err := dm.SetDeviceState(userID, profile.ActionDeviceID, true, 100)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Turned ON %s (%s)", dev.Name, dev.Room), nil
		}
	case "turn_off":
		if profile.ActionDeviceID != "" {
			dev, err := dm.SetDeviceState(userID, profile.ActionDeviceID, false, 0)
			if err != nil {
				return "", err
			}
			return fmt.Sprintf("Turned OFF %s (%s)", dev.Name, dev.Room), nil
		}
	case "toggle":
		if profile.ActionDeviceID != "" {
			dev, err := dm.ToggleDevice(userID, profile.ActionDeviceID)
			if err != nil {
				return "", err
			}
			stateStr := "OFF"
			if dev.State {
				stateStr = "ON"
			}
			return fmt.Sprintf("Toggled %s to %s", dev.Name, stateStr), nil
		}
	case "scene":
		if profile.ActionSceneID != "" {
			if err := dm.ApplyScene(userID, profile.ActionSceneID); err != nil {
				return "", err
			}
			return fmt.Sprintf("Activated scene '%s'", profile.ActionSceneID), nil
		}
	}
	return "No automated action (Notification only)", nil
}

// ArchiveActivitiesOlderThan archives activities older than the specified duration to RustFS partitioned by date.
func (dm *DeviceManager) ArchiveActivitiesOlderThan(cutoff time.Duration) (map[string]int, error) {
	dm.mu.Lock()
	defer dm.mu.Unlock()

	if dm.storageClient == nil {
		return nil, fmt.Errorf("storage client not configured")
	}

	threshold := time.Now().Add(-cutoff)
	archivedCounts := make(map[string]int)

	for userID, items := range dm.activities {
		var toKeep []model.ActivityItem
		toArchiveByDate := make(map[string][]model.ActivityItem)

		for _, item := range items {
			if item.Timestamp.Before(threshold) {
				dateStr := item.Timestamp.Format("2006-01-02")
				toArchiveByDate[dateStr] = append(toArchiveByDate[dateStr], item)
			} else {
				toKeep = append(toKeep, item)
			}
		}

		totalArchivedUser := 0
		for dateStr, dateItems := range toArchiveByDate {
			data, err := json.MarshalIndent(dateItems, "", "  ")
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err = dm.storageClient.UploadArchivedActivities(ctx, userID, dateStr, data)
			cancel()
			if err == nil {
				totalArchivedUser += len(dateItems)
			}
		}

		if totalArchivedUser > 0 {
			dm.activities[userID] = toKeep
			archivedCounts[userID] = totalArchivedUser
		}
	}

	return archivedCounts, nil
}

func (dm *DeviceManager) activityArchiveWorker() {
	ticker := time.NewTicker(30 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-dm.stopChan:
			return
		case <-ticker.C:
			// Automatically archive activity ledger entries older than 24 hours to RustFS
			_, _ = dm.ArchiveActivitiesOlderThan(24 * time.Hour)
		}
	}
}

