package service

// keptEnv is the environment a service on Windows keeps from the shell that
// installed it, beyond tm's own: none, as a Run entry starts with the user's.
var keptEnv []string
