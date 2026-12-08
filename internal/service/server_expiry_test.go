package service

import (
	"testing"
)

func TestServerExpiryDate(t *testing.T) {
	svc, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	date := "2028-02-29"
	input := ServerInput{Alias: "renewal", Host: "example.test", Port: 22, User: "root", ExpiryDate: &date}
	server, err := svc.AddServer(input)
	if err != nil {
		t.Fatal(err)
	}
	input.ID = server.ID

	checkDate := func(want string) {
		t.Helper()
		servers, err := svc.ListServers()
		if err != nil || len(servers) != 1 {
			t.Fatalf("list servers: %v, %v", servers, err)
		}
		if got := servers[0].ExpiryDate; got != want {
			t.Fatalf("expiry date = %q, want %q", got, want)
		}
	}
	checkDate(date)

	input.ExpiryDate = nil
	input.Note = "updated by an older caller"
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	checkDate(date)

	invalid := "2027-02-29"
	input.ExpiryDate = &invalid
	if err := svc.UpdateServer(input); err == nil {
		t.Fatal("accepted an invalid calendar date")
	}
	checkDate(date)

	renewed := "2029-02-28"
	input.ExpiryDate = &renewed
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	checkDate(renewed)

	empty := ""
	input.ExpiryDate = &empty
	if err := svc.UpdateServer(input); err != nil {
		t.Fatal(err)
	}
	checkDate("")
}
