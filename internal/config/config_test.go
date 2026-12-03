package config

import "testing"

func TestNapCatEnvironment(t *testing.T) {
 t.Setenv("MODELHARBOR_ADDRESS", "127.0.0.1:18080")
 t.Setenv("MODELHARBOR_DATA_DIR", t.TempDir())
 t.Setenv("MODELHARBOR_ADMIN_TOKEN", "")
 t.Setenv("MODELHARBOR_NAPCAT_URL", "http://127.0.0.1:3000")
 t.Setenv("MODELHARBOR_NAPCAT_TOKEN", "napcat-secret")
 c, err := Load()
 if err != nil || c.NapCatURL != "http://127.0.0.1:3000" || c.NapCatToken != "napcat-secret" { t.Fatal("NapCat environment not loaded", err) }
 t.Setenv("MODELHARBOR_NAPCAT_URL", "")
 t.Setenv("MODELHARBOR_NAPCAT_TOKEN", "")
 c, err = Load()
 if err != nil || c.NapCatURL != "" || c.NapCatToken != "" { t.Fatal("NapCat must default to disabled", err) }
}
