// Package matchmaking runs the rating-based queue.
//
//   - Waiting players live in the sorted set mm:queue:{tc} (score = rating),
//     with join times in the hash mm:joined.
//   - One instance at a time runs the matcher every 500 ms, chosen with the
//     mm:leader lease.
//   - The allowed rating gap starts at ±100 and widens by 50 every 5 s of
//     waiting, up to ±400.
//   - A Lua script removes both players of a pair or neither, so no one is
//     matched twice.
package matchmaking
