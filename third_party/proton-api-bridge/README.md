Source: https://github.com/henrybear327/Proton-API-Bridge v1.0.0 (MIT).

Only runtime sources are included. The local change passes an optional HTTP transport from common.Config through Login to the Proton manager so each mount can use its own proxy. Remove the replacement once upstream exposes this option.
