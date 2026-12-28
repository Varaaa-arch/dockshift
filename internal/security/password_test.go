package security

import "testing"

func TestHashAndVerifyPassword(t *testing.T) {
	password := "dockshift123"

	hash, err := HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}

	if hash == password {
		t.Fatal("password stored as plaintext")
	}

	if err := VerifyPassword(hash, password); err != nil {
		t.Fatalf("valid password rejected: %v", err)
	}
}

func TestVerifyInvalidPassword(t *testing.T) {
	hash, err := HashPassword("dockshift123")
	if err != nil {
		t.Fatal(err)
	}

	if err := VerifyPassword(hash, "wrongpassword"); err == nil {
		t.Fatal("invalid password accepted")
	}
}

func TestRejectShortPassword(t *testing.T) {
	_, err := HashPassword("1234567")
	if err == nil {
		t.Fatal("short password accepted")
	}
}

func TestPasswordHashUsesRandomSalt(t *testing.T) {
	first, err := HashPassword("dockshift123")
	if err != nil {
		t.Fatal(err)
	}

	second, err := HashPassword("dockshift123")
	if err != nil {
		t.Fatal(err)
	}

	if first == second {
		t.Fatal("password hashes should be different")
	}
}
