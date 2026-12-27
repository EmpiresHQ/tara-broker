// swift-tools-version: 6.0
import PackageDescription

let package = Package(
    name: "Tara",
    platforms: [.macOS(.v13)],
    products: [
        .library(name: "TaraControl", targets: ["TaraControl"]),
        .executable(name: "Tara", targets: ["TaraApp"]),
    ],
    targets: [
        .target(name: "TaraControl"),
        .executableTarget(name: "TaraApp", dependencies: ["TaraControl"]),
        .testTarget(name: "TaraControlTests", dependencies: ["TaraControl"]),
    ],
    swiftLanguageModes: [.v5]
)
