package rpc

// DBConflictCode reports whether a helper code indicates a database/user
// already-exists conflict, which the REST layer answers with 409.
func DBConflictCode(code string) bool { return code == CodeDBExists }
