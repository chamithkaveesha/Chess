// Package matchmaking pairs waiting players by rating.
//
//   - Waiting players live in the sorted set mm:queue:{tc} (score = rating),
//     with join times in the hash mm:joined. Package store reads and writes
//     them.
//   - The matcher runs every 500 ms. The allowed rating gap starts at ±100 and
//     widens by 50 every 5 s of waiting, up to ±400.
//   - One server at a time runs the matcher, chosen with the mm:leader lease.
//   - A Lua script removes both players of a pair or neither, so no one is
//     matched twice, not even by two servers that both think they lead.
package matchmaking
