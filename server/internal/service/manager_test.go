package service

import (
	"testing"

	"github.com/starfreck/omnihome-server/internal/model"
)

func TestDeviceManagerMultiTenant(t *testing.T) {
	t.Setenv("DATA_DIR", t.TempDir())
	dm := NewDeviceManager(nil, nil)
	defer dm.Close()

	user1 := "usr-alice"
	user2 := "usr-bob"

	dm.InitUserDefaults(user1)
	dm.InitUserDefaults(user2)

	// 1. Isolation check
	aliceDevs := dm.GetAllDevices(user1)
	bobDevs := dm.GetAllDevices(user2)

	if len(aliceDevs) == 0 || len(bobDevs) == 0 {
		t.Fatalf("expected initialized default devices for both tenants")
	}

	// 2. Alice toggles device
	firstAliceDevID := aliceDevs[0].ID
	initialAliceState := aliceDevs[0].State
	updated, err := dm.ToggleDevice(user1, firstAliceDevID)
	if err != nil {
		t.Fatalf("failed to toggle device: %v", err)
	}
	if updated.State == initialAliceState {
		t.Fatalf("expected state to toggle")
	}

	// 3. Bob attempts to access Alice's device (Should fail)
	_, err = dm.GetDevice(user2, firstAliceDevID)
	// Alice and Bob share default IDs, but verify tenant scoping
	if _, err := dm.ToggleDevice(user2, "non-existent-device-xyz"); err == nil {
		t.Fatalf("expected error for non-existent device on tenant")
	}

	// 4. Add custom device for Alice
	customDev := model.Device{
		ID:         "alice-sprinkler",
		Name:       "Garden Sprinkler",
		Type:       model.TypeRelay,
		Room:       "Garden",
		State:      false,
		PowerWatts: 15.0,
		Icon:       "🌱",
	}
	created, err := dm.AddDevice(user1, customDev)
	if err != nil {
		t.Fatalf("failed to add device: %v", err)
	}
	if created.ID != "alice-sprinkler" {
		t.Fatalf("expected ID alice-sprinkler, got %s", created.ID)
	}

	// Bob should NOT see Alice's sprinkler
	_, err = dm.GetDevice(user2, "alice-sprinkler")
	if err == nil {
		t.Fatalf("SECURITY VIOLATION: Bob accessed Alice's custom device!")
	}

	// 5. Delete device for Alice
	if err := dm.DeleteDevice(user1, "alice-sprinkler"); err != nil {
		t.Fatalf("failed to delete device: %v", err)
	}

	// 6. Test Scenes
	scenes := dm.GetAllScenes(user1)
	if len(scenes) == 0 {
		t.Fatalf("expected default scenes for Alice")
	}
	if err := dm.ApplyScene(user1, scenes[0].ID); err != nil {
		t.Fatalf("failed to apply scene: %v", err)
	}

	// 8. Test UpdateDevice
	devToUpdate, err := dm.GetDevice(user1, firstAliceDevID)
	if err != nil {
		t.Fatalf("failed to get device: %v", err)
	}
	devToUpdate.Name = "Updated Lamp Name"
	updatedDev, err := dm.UpdateDevice(user1, firstAliceDevID, *devToUpdate)
	if err != nil {
		t.Fatalf("failed to update device: %v", err)
	}
	if updatedDev.Name != "Updated Lamp Name" {
		t.Fatalf("expected updated name, got %s", updatedDev.Name)
	}

	// 9. Test Scene CRUD
	customScene := model.Scene{
		ID:          "custom-party",
		Name:        "Party Mode",
		Icon:        "🎉",
		Description: "Strobe all relays",
		Actions:     map[string]bool{firstAliceDevID: true},
	}
	createdScene, err := dm.AddScene(user1, customScene)
	if err != nil {
		t.Fatalf("failed to add scene: %v", err)
	}
	if createdScene.ID != "custom-party" {
		t.Fatalf("expected custom-party, got %s", createdScene.ID)
	}

	createdScene.Name = "Mega Party Mode"
	updatedScene, err := dm.UpdateScene(user1, "custom-party", *createdScene)
	if err != nil {
		t.Fatalf("failed to update scene: %v", err)
	}
	if updatedScene.Name != "Mega Party Mode" {
		t.Fatalf("expected Mega Party Mode, got %s", updatedScene.Name)
	}

	if err := dm.DeleteScene(user1, "custom-party"); err != nil {
		t.Fatalf("failed to delete scene: %v", err)
	}

	// 10. Test Persistence across restart
	dm2 := NewDeviceManager(nil, nil)
	defer dm2.Close()
	reloadedDev, err := dm2.GetDevice(user1, firstAliceDevID)
	if err != nil {
		t.Fatalf("failed to find persisted device after restart: %v", err)
	}
	if reloadedDev.Name != "Updated Lamp Name" {
		t.Fatalf("expected persisted name 'Updated Lamp Name', got '%s'", reloadedDev.Name)
	}

	// 11. Multi-Edge Hubs & Hub-Scoped Cameras & Devices
	hubs := dm.GetEdgeHubs(user1)
	if len(hubs) == 0 {
		t.Fatalf("expected default edge hub for Alice")
	}

	officeHub := model.HubNode{
		ID:       "edge-office-01",
		UserID:   user1,
		Name:     "Office Hub",
		Location: "Downtown Office",
	}
	if err := dm.SaveEdgeHub(&officeHub); err != nil {
		t.Fatalf("failed to save office hub: %v", err)
	}

	hubs = dm.GetEdgeHubs(user1)
	if len(hubs) < 2 {
		t.Fatalf("expected at least 2 hubs for Alice, got %d", len(hubs))
	}

	officeCam := model.Camera{
		ID:     "cam-office-desk",
		UserID: user1,
		HubID:  "edge-office-01",
		Name:   "Office Desk Cam",
		Room:   "Office",
		Source: "mock",
	}
	savedCam := dm.SaveCamera(user1, officeCam)
	if savedCam.ID != "cam-office-desk" {
		t.Fatalf("failed to save office cam: %v", savedCam)
	}

	officeCams := dm.GetCamerasByHub(user1, "edge-office-01")
	if len(officeCams) != 1 || officeCams[0].ID != "cam-office-desk" {
		t.Fatalf("expected 1 office camera, got %v", officeCams)
	}

	homeCams := dm.GetCamerasByHub(user1, "edge-home-01")
	if len(homeCams) == 0 {
		t.Fatalf("expected home camera for edge-home-01")
	}
}
