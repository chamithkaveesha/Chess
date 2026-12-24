// Package matchmaking pairs waiting players by rating.
//
//   - Waiting players live in the sorted set mm:queue:{tc} (score = rating),
//     with join times in the hash mm:joined. Package store reads and writes
//     them.
//   - The matcher runs every 500 ms. The allowed rating gap starts at ±100 and
//     widens by 50 every 5 s of waiting, up to ±400.
//   - A Lua script removes both players of a pair or neither, so no one is
//     matched twice.
//
// Every server runs the matcher for now. Later, the mm:leader lease picks
// one instance.
package matchmaking
