// swift-tools-version: 5.9
// The generator of apps/shared/HypomnemaKit's Client API client, kept out of the app's package graph as the Go
// generators are kept in tools/ (`make swift-api-generate`).

import PackageDescription

let package = Package(
    name: "tools",
    dependencies: [
        .package(url: "https://github.com/apple/swift-openapi-generator", exact: "1.14.4")
    ],
    targets: [
        .target(name: "tools", path: "Sources")
    ])
