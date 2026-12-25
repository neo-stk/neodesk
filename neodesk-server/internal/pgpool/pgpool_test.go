package pgpool

import "testing"

// TestPoolSize: an address without pool_max_conns gets a pool of 10 to 20
// connections, which leaves room for four servers on a PostgreSQL that
// takes 100; an address with it gets what it says, also less.
func TestPoolSize(t *testing.T) {
	for dsn, want := range map[string]int32{
		"postgres://u:p@localhost/neodesk?pool_max_conns=3":    3,
		"postgres://u:p@localhost/neodesk?pool_max_conns=60":   60,
		"host=localhost dbname=neodesk pool_max_conns=4":       4,
		"postgres://u:p@localhost/neodesk?sslmode=disable":     DefaultConns(),
		"host=localhost dbname=neodesk application_name=other": DefaultConns(),
	} {
		config, err := ParseConfig(dsn)
		if err != nil {
			t.Fatalf("%s: %v", dsn, err)
		}
		if config.MaxConns != want {
			t.Errorf("%s: %d connections, want %d", dsn, config.MaxConns, want)
		}
	}
	const forAdministrators = 3
	if n := DefaultConns(); n < 10 || 4*n > 100-forAdministrators-10 {
		t.Errorf("%d connections by default", n)
	}
}
