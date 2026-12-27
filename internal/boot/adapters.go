package boot

import (
	// Adapter self-registration: blank imports pull each adapter's init()
	// into the binary. This is the ONLY coupling point; the registry itself
	// never imports an adapter.
	_ "github.com/vismod/vismod/internal/moderate/adapters/google"
	_ "github.com/vismod/vismod/internal/moderate/adapters/hive"
	_ "github.com/vismod/vismod/internal/moderate/adapters/microsoft"
	_ "github.com/vismod/vismod/internal/moderate/adapters/shieldgemma"
)
