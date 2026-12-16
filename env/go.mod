module github.com/witsaba/go-pi/env

go 1.26.0

require (
	github.com/fsnotify/fsnotify v1.10.1
	github.com/witsaba/go-pi v1.11.40
	golang.org/x/sys v0.48.0
)

require (
	golang.org/x/image v0.41.0 // indirect
	golang.org/x/text v0.37.0 // indirect
)

// The root module is this repository's parent directory. A replace directive
// in a dependency module is ignored by consumers, so the published env module
// still resolves github.com/witsaba/go-pi v1.11.39 from the module proxy.
replace github.com/witsaba/go-pi => ../
