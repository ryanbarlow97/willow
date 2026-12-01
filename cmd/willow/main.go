// Command willow runs and administers a Willow server: it creates a
// repository, serves it to wlw over the JSON API, manages its users and
// areas, and verifies its integrity. See willow(1) in Documentation.
package main

import "github.com/ryanbarlow97/willow/admin"

func main() { admin.Main() }
