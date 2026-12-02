// Package ownership gives each game exactly one owner instance.
//
//   - The owner holds game:{id}:owner (TTL 10 s), renews it every 3 s and
//     stamps heartbeat_at in the game hash.
//   - Every instance runs a sweeper every 2 s: for each id in games:active
//     with no owner, it tries SET game:{id}:owner <me> NX PX 10000.
//   - The winner charges the side to move only up to heartbeat_at, then
//     publishes a full state so both players resync.
//   - Fencing: state is saved through a Lua script that checks this instance
//     still holds the lease.
package ownership
