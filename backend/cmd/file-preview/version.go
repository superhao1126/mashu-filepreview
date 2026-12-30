package main

// buildVersion is overridden at build time via -ldflags="-X main.buildVersion=vX.Y.Z".
var buildVersion = "dev"

// packagedBuild is set to "true" in packaged releases via -ldflags="-X main.packagedBuild=true".
var packagedBuild = ""
