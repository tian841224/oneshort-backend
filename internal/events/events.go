// Package events holds the hand-written payload types of realtime events (the `data`
// field). api/events.yaml documents the same payloads for the frontend; the test in this
// package keeps the two in sync.
//
// Rules (docs/design/05 §2.3): IDs + revision + the fewest fields the frontend cannot
// show without calling REST; no sensitive data. JSON names are snake_case. A field
// without omitempty is required in api/events.yaml.
package events

// SystemResync (system.resync): the client must resubscribe and reload the current screen
// over REST.
type SystemResync struct{}

// All maps each event type to its payload type. Add every new event here.
var All = map[string]any{
	"system.resync": SystemResync{},
}
