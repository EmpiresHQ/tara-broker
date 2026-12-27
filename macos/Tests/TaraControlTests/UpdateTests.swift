import Foundation
import Testing
@testable import TaraControl

@Suite("Update button")
struct UpdateTests {
    @Test func updateRunsCommandsInOrderWithoutCleanupOverride() async throws {
        let env = ["PATH": "/opt/homebrew/bin:/usr/bin:/bin:/Users/tester/.local/bin:/Users/tester/bin:/usr/local/bin:/usr/sbin:/sbin"]
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let store = MemoryUpdateStore()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        #expect(model.availableVersion == "v1.2.0")
        await model.startUpdate()

        let expectedCalls: [UpdateProcessCall] = [
            UpdateProcessCall(
                executable: "/opt/homebrew/bin/brew",
                arguments: ["update"],
                environment: env
            ),
            UpdateProcessCall(
                executable: "/opt/homebrew/bin/brew",
                arguments: ["upgrade", "tara-broker"],
                environment: env
            ),
            UpdateProcessCall(
                executable: "/opt/homebrew/bin/tara-brokerd",
                arguments: ["version"],
                environment: env
            ),
            UpdateProcessCall(
                executable: "/opt/homebrew/bin/brew",
                arguments: ["services", "restart", "tara-broker"],
                environment: env
            ),
            UpdateProcessCall(
                executable: "/opt/homebrew/bin/tara-brokerd",
                arguments: ["agents", "install", "-skills-only"],
                environment: env
            ),
            UpdateProcessCall(
                executable: "/usr/bin/open",
                arguments: ["-n", "/opt/homebrew/opt/tara-broker/Tara.app"],
                environment: env
            ),
        ]
        #expect(runner.calls == expectedCalls)
        let allEnvironmentKeys = runner.calls.allSatisfy { call in
            Set(call.environment.keys) == ["PATH"]
        }
        #expect(allEnvironmentKeys)
        let hasCleanupOverride = runner.calls.contains { call in
            call.arguments.contains(where: { $0.contains("cleanup") || $0.contains("autoremove") })
        }
        #expect(!hasCleanupOverride)
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(store.record == nil)
        #expect(model.updateNote == nil)
        #expect(quit.value == 1)
    }

    @Test func updateStopsAtFirstFailureAtEachStep() async throws {
        for failStep in UpdateStep.allCases {
            let broker = UpdateBrokerBox(
                running: true,
                about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
            )
            let store = MemoryUpdateStore()
            let runner = UpdateFakeRunner { executable, arguments, _ in
                if failStep == .brewUpdate && arguments == ["update"] {
                    return ProcessResult(exitCode: 1, errorOutput: "update failed\n")
                }
                if failStep == .brewUpgrade && arguments == ["upgrade", "tara-broker"] {
                    return ProcessResult(exitCode: 1, errorOutput: "upgrade failed\n")
                }
                if failStep == .checkVersion && arguments == ["version"] {
                    return ProcessResult(exitCode: 0, output: "not a version\n")
                }
                if failStep == .restartBroker && arguments == ["services", "restart", "tara-broker"] {
                    broker.setRunning(false)
                    return ProcessResult(exitCode: 1, errorOutput: "restart failed\n")
                }
                if failStep == .updateSkills && arguments == ["agents", "install", "-skills-only"] {
                    return ProcessResult(exitCode: 1, errorOutput: "cannot write skill\n")
                }
                if failStep == .relaunch && executable == "/usr/bin/open" {
                    return ProcessResult(exitCode: 1, errorOutput: "could not open\n")
                }
                return standardUpdateResult(executable: executable, arguments: arguments)
            }
            let model = makeUpdateModel(broker: broker, runner: runner, store: store)
            let quit = UpdateCounter()
            model.setOnQuitAfterRelaunch {
                _ = quit.increment()
            }
            await model.refreshStatus()
            await model.startUpdate()

            let expectedCalls: Int
            switch failStep {
            case .brewUpdate:
                expectedCalls = 1
            case .brewUpgrade:
                expectedCalls = 2
            case .checkVersion:
                expectedCalls = 3
            case .restartBroker:
                expectedCalls = 4
            case .updateSkills:
                expectedCalls = 5
            case .relaunch:
                expectedCalls = 6
            }
            let failure = model.updateFailure
            #expect(failure?.step == failStep)
            #expect(failure?.message.contains(failStep.title) == true)
            #expect(model.updateRecord?.nextStep == failStep)
            #expect(store.record?.nextStep == failStep)
            #expect(runner.calls.count == expectedCalls)
            #expect(quit.value == 0)
            if failStep == .brewUpdate || failStep == .brewUpgrade {
                #expect(model.brokerRunning)
                #expect(!runner.calls.contains(where: { $0.arguments == ["services", "restart", "tara-broker"] }))
            }
        }
    }

    @Test func failedRestartShowsBrokerDownAndRetryRestarts() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let store = MemoryUpdateStore()
        let restartAttempt = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                if restartAttempt.increment() == 1 {
                    broker.setRunning(false)
                } else {
                    broker.setRunning(true)
                    broker.setAbout(makeAbout(version: "v1.2.0", latest: "v1.2.0", newer: false))
                }
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(!model.brokerRunning)
        #expect(model.statusMessage == "The broker is not running.")
        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.message == "Failed at Restart broker: The broker was not running after the restart.")
        #expect(model.updatePhase == .failed(
            failure: UpdateFailure(step: .restartBroker, detail: "The broker was not running after the restart."),
            installedVersion: "1.2.0"
        ))
        #expect(model.updateRecord == UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .restartBroker,
            installedVersion: "1.2.0"
        ))
        #expect(runner.calls.count == 4)
        #expect(quit.value == 0)

        await model.retryUpdate()

        #expect(model.brokerRunning)
        #expect(model.statusMessage == nil)
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 7)
        #expect(runner.calls[4].arguments == ["services", "restart", "tara-broker"])
        #expect(runner.calls[5].arguments == ["agents", "install", "-skills-only"])
        #expect(runner.calls[6].executable == "/usr/bin/open")
        #expect(quit.value == 1)
    }

    @Test func restartWaitsForBrokerSocketBeforeFailing() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                broker.setRunning(false)
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let waits = UpdateCounter()
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore(),
            updateWait: { _ in
                await Task.yield()
                if waits.increment() == 1 {
                    broker.setRunning(true)
                }
            }
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(waits.value == 1)
        #expect(model.brokerRunning)
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 6)
        #expect(quit.value == 1)
    }

    @Test func stalledBrokerProbeTimesOutAndKeepsRetry() async throws {
        let gate = AsyncGate()
        defer {
            gate.open()
        }
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                broker.setServicesGate(gate)
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore(),
            updateProbeTimeout: 0.05
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.detail == "The broker did not respond after the restart.")
        #expect(!model.brokerRunning)
        #expect(model.statusMessage == "The broker did not respond.")
        #expect(model.updateRecord?.nextStep == .restartBroker)
        #expect(runner.calls.count == 4)
        #expect(!runner.calls.contains(where: { $0.executable == "/usr/bin/open" }))
        #expect(quit.value == 0)
    }

    @Test func restartFailureUsesPastTenseAndSuccessfulRefreshUpdatesState() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                broker.setRunning(false)
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore()
        )

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.message == "Failed at Restart broker: The broker was not running after the restart.")
        #expect(!model.brokerRunning)
        #expect(model.updateRecord?.nextStep == .restartBroker)

        broker.setRunning(true)
        broker.setServices([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ])
        await model.refreshStatus()

        #expect(model.brokerRunning)
        #expect(model.rows.map(\.service) == ["health"])
        #expect(model.rows.first?.kind == .connected)
        #expect(model.updateFailure?.message == "Failed at Restart broker: The broker was not running after the restart.")
        #expect(model.updateFailure?.message.contains("is not running") == false)
        #expect(model.updateRecord?.nextStep == .restartBroker)
    }

    @Test func skillsCommandKeepsInjectedPathAndCommonAssistantDirs() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let runner = UpdateFakeRunner { executable, arguments, environment in
            if arguments == ["agents", "install", "-skills-only"] {
                let path = environment["PATH"] ?? ""
                let found = path.split(separator: ":").map(String.init).contains("/custom/assistant/bin")
                if found {
                    return ProcessResult(exitCode: 0)
                }
                return ProcessResult(
                    exitCode: 1,
                    errorOutput: "tara-brokerd: no supported agents found on this machine\n"
                )
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore(),
            environment: [
                "PATH": "/custom/assistant/bin:/usr/bin:/bin",
                "HOME": "/Users/tester",
            ]
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        let skillsCall = runner.calls.first(where: { $0.arguments == ["agents", "install", "-skills-only"] })
        let path = skillsCall?.environment["PATH"] ?? ""
        let directories = path.split(separator: ":").map(String.init)
        #expect(directories.first == "/opt/homebrew/bin")
        #expect(directories.contains("/custom/assistant/bin"))
        #expect(directories.contains("/Users/tester/.local/bin"))
        #expect(directories.contains("/Users/tester/bin"))
        #expect(directories.contains("/usr/local/bin"))
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateNote == nil)
        #expect(quit.value == 1)
    }

    @Test func unchangedVersionWaitsAndRetryStartsAtBrewUpdate() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let store = MemoryUpdateStore()
        let versionCalls = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["version"] {
                let text = versionCalls.increment() == 1
                    ? "tara-brokerd v1.0.0\n"
                    : "tara-brokerd v1.2.0\n"
                return ProcessResult(exitCode: 0, output: text)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updatePhase == .waitingForFormula(installedVersion: "1.0.0"))
        #expect(model.updateRecord == UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .brewUpdate
        ))
        #expect(store.record == model.updateRecord)
        #expect(runner.calls.map(\.arguments) == [
            ["update"],
            ["upgrade", "tara-broker"],
            ["version"],
        ])
        #expect(quit.value == 0)

        await model.retryUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 9)
        #expect(runner.calls[3].arguments == ["update"])
        #expect(runner.calls[4].arguments == ["upgrade", "tara-broker"])
        #expect(runner.calls[5].arguments == ["version"])
        #expect(runner.calls[6].arguments == ["services", "restart", "tara-broker"])
        #expect(runner.calls[7].arguments == ["agents", "install", "-skills-only"])
        #expect(runner.calls[8].executable == "/usr/bin/open")
        #expect(quit.value == 1)
    }

    @Test func olderVersionAlsoWaitsForFormula() async throws {
        let cases: [(String, String)] = [
            ("tara-brokerd v0.9.0\n", "0.9.0"),
            ("tara-brokerd 0.3.12\n", "0.3.12"),
        ]
        for (output, expected) in cases {
            let broker = UpdateBrokerBox(
                running: true,
                about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
            )
            let runner = UpdateFakeRunner { executable, arguments, _ in
                if arguments == ["version"] {
                    return ProcessResult(exitCode: 0, output: output)
                }
                return standardUpdateResult(executable: executable, arguments: arguments)
            }
            let model = makeUpdateModel(
                broker: broker,
                runner: runner,
                store: MemoryUpdateStore()
            )
            await model.refreshStatus()
            await model.startUpdate()

            #expect(model.updatePhase == .waitingForFormula(installedVersion: expected))
            #expect(runner.calls.count == 3)
            #expect(model.updateRecord?.nextStep == .brewUpdate)
        }
    }

    @Test func intermediateTargetAndLaterVersionsContinue() async throws {
        let cases: [(String, String)] = [
            ("tara-brokerd v1.1.0\n", "1.1.0"),
            ("tara-brokerd 1.2.0\n", "1.2.0"),
            ("tara-brokerd v1.3.0\n", "1.3.0"),
        ]
        for (output, expected) in cases {
            let broker = UpdateBrokerBox(
                running: true,
                about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
            )
            let runner = UpdateFakeRunner { executable, arguments, _ in
                if arguments == ["version"] {
                    return ProcessResult(exitCode: 0, output: output)
                }
                return standardUpdateResult(executable: executable, arguments: arguments)
            }
            let model = makeUpdateModel(
                broker: broker,
                runner: runner,
                store: MemoryUpdateStore()
            )
            let quit = UpdateCounter()
            model.setOnQuitAfterRelaunch {
                _ = quit.increment()
            }
            await model.refreshStatus()
            await model.startUpdate()

            #expect(model.updatePhase == .finished(
                installedVersion: expected,
                skillsSkipped: false
            ))
            #expect(model.updateRecord == nil)
            #expect(runner.calls.count == 6)
            #expect(quit.value == 1)
        }
    }

    @Test func unreadableVersionOutputIsFailure() async throws {
        let cases = [
            "garbage\n",
            "",
            "tara-brokerd\n",
            "tara-brokerd v1.2\n",
            "tara-brokerd v1.2.0 extra\n",
            "tara-brokerd v1.2.0\nmore\n",
        ]
        for output in cases {
            let broker = UpdateBrokerBox(
                running: true,
                about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
            )
            let runner = UpdateFakeRunner { executable, arguments, _ in
                if arguments == ["version"] {
                    return ProcessResult(exitCode: 0, output: output)
                }
                return standardUpdateResult(executable: executable, arguments: arguments)
            }
            let model = makeUpdateModel(
                broker: broker,
                runner: runner,
                store: MemoryUpdateStore()
            )
            await model.refreshStatus()
            await model.startUpdate()

            #expect(model.updateFailure?.step == .checkVersion)
            #expect(model.updateFailure?.detail == "The installed version could not be read.")
            #expect(model.updateRecord?.nextStep == .checkVersion)
            #expect(runner.calls.count == 3)
            #expect(!runner.calls.contains(where: { $0.executable == "/usr/bin/open" }))
        }
    }

    @Test func versionCommandFailureIsFailure() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["version"] {
                return ProcessResult(exitCode: 1, errorOutput: "command failed\n")
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore()
        )
        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updateFailure?.step == .checkVersion)
        #expect(model.updateFailure?.detail == "command failed")
        #expect(model.updateRecord?.nextStep == .checkVersion)
        #expect(runner.calls.count == 3)
    }

    @Test func retryResumesWithBrokerDownAndNewerFalse() async throws {
        let broker = UpdateBrokerBox(
            running: false,
            about: makeAbout(version: "v1.2.0", latest: "v1.2.0", newer: false)
        )
        let store = MemoryUpdateStore(record: UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .brewUpdate
        ))
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                broker.setRunning(true)
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        #expect(!model.brokerRunning)
        #expect(model.availableVersion == nil)
        #expect(model.hasUnfinishedUpdate)

        await model.retryUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 6)
        #expect(quit.value == 1)
    }

    @Test func retryWorksWhenOldKegNoLongerExists() async throws {
        let oldKeg = "/opt/homebrew/Cellar/tara-broker/1.0.0/Tara.app"
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.2.0", latest: "v1.2.0", newer: false)
        )
        let store = MemoryUpdateStore(record: UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .checkVersion
        ))
        let runner = UpdateFakeRunner { executable, arguments, _ in
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: store,
            fileExists: { path in
                if path == oldKeg {
                    return false
                }
                return path == "/opt/homebrew/bin/brew"
            }
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.retryUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 4)
        #expect(runner.calls.last?.executable == "/usr/bin/open")
        #expect(runner.calls.last?.arguments == ["-n", "/opt/homebrew/opt/tara-broker/Tara.app"])
        let usedCellar = runner.calls.contains { call in
            call.executable.contains("Cellar")
                || call.arguments.contains(where: { $0.contains("Cellar") })
        }
        #expect(!usedCellar)
        #expect(quit.value == 1)
    }

    @Test func reopenedUpdateWithNoSocketRunsVersionCheck() async throws {
        let broker = UpdateBrokerBox(running: false, about: nil)
        let store = MemoryUpdateStore(record: UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .checkVersion
        ))
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["version"] {
                return ProcessResult(exitCode: 0, output: "tara-brokerd v1.0.0\n")
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)

        await model.refreshStatus()
        let servicesBefore = broker.servicesCalls
        await model.retryUpdate()

        #expect(broker.servicesCalls == servicesBefore)
        #expect(runner.calls.map(\.arguments) == [["version"]])
        #expect(model.updatePhase == .waitingForFormula(installedVersion: "1.0.0"))
        #expect(model.updateRecord?.nextStep == .brewUpdate)
    }

    @Test func noSupportedAgentsLineSkipsSkillsAndShowsNote() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let store = MemoryUpdateStore()
        let expectedNote = "No skills were updated: no supported assistant was found on this Mac."
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["agents", "install", "-skills-only"] {
                return ProcessResult(
                    exitCode: 1,
                    errorOutput: "tara-brokerd: no supported agents found on this machine\n"
                )
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: true))
        #expect(model.updateFailure == nil)
        #expect(model.updateNote == expectedNote)
        #expect(model.updateRecord == nil)
        #expect(store.record == nil)
        #expect(store.storedNote == expectedNote)
        #expect(runner.calls.count == 6)
        #expect(runner.calls.last?.executable == "/usr/bin/open")
        #expect(quit.value == 1)

        let reopened = makeUpdateModel(broker: broker, runner: runner, store: store)
        #expect(reopened.updateNote == expectedNote)
        #expect(store.storedNote == nil)
    }

    @Test func skippedSkillsNoteSurvivesReopenAndRetry() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let store = MemoryUpdateStore()
        let expectedNote = "No skills were updated: no supported assistant was found on this Mac."
        let openCalls = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["agents", "install", "-skills-only"] {
                return ProcessResult(
                    exitCode: 1,
                    errorOutput: "tara-brokerd: no supported agents found on this machine\n"
                )
            }
            if executable == "/usr/bin/open" {
                if openCalls.increment() == 1 {
                    return ProcessResult(exitCode: 1, errorOutput: "could not launch\n")
                }
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let first = makeUpdateModel(broker: broker, runner: runner, store: store)
        await first.refreshStatus()
        await first.startUpdate()

        #expect(first.updateNote == expectedNote)
        #expect(first.updateRecord?.nextStep == .relaunch)
        #expect(store.storedNote == expectedNote)

        let reopened = makeUpdateModel(broker: broker, runner: runner, store: store)
        #expect(reopened.updateNote == expectedNote)
        #expect(store.storedNote == expectedNote)

        let reopenedAgain = makeUpdateModel(broker: broker, runner: runner, store: store)
        #expect(reopenedAgain.updateNote == expectedNote)
        #expect(store.storedNote == expectedNote)
        let quit = UpdateCounter()
        reopenedAgain.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await reopenedAgain.retryUpdate()

        #expect(reopenedAgain.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: true))
        #expect(reopenedAgain.updateRecord == nil)
        #expect(store.storedNote == expectedNote)
        #expect(quit.value == 1)

        let next = makeUpdateModel(broker: broker, runner: runner, store: store)
        #expect(next.updateNote == expectedNote)
        #expect(store.storedNote == nil)
    }

    @Test func noSupportedAgentsLineMustMatchExactly() async throws {
        let cases: [(Int32, String)] = [
            (2, "tara-brokerd: no supported agents found on this machine\n"),
            (
                1,
                "tara-brokerd: no supported agents found on this machine\nextra\n"
            ),
            (
                1,
                "warning\ntara-brokerd: no supported agents found on this machine\n"
            ),
            (
                1,
                "tara-brokerd: no supported agents found on this machine \n"
            ),
            (
                1,
                "tara-brokerd: no supported agents found on this machine\n\n"
            ),
        ]
        for (exitCode, errorOutput) in cases {
            let broker = UpdateBrokerBox(
                running: true,
                about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
            )
            let runner = UpdateFakeRunner { executable, arguments, _ in
                if arguments == ["agents", "install", "-skills-only"] {
                    return ProcessResult(exitCode: exitCode, errorOutput: errorOutput)
                }
                return standardUpdateResult(executable: executable, arguments: arguments)
            }
            let model = makeUpdateModel(
                broker: broker,
                runner: runner,
                store: MemoryUpdateStore()
            )
            await model.refreshStatus()
            await model.startUpdate()

            #expect(model.updateFailure?.step == .updateSkills)
            #expect(model.updateNote == nil)
            #expect(model.updateRecord?.nextStep == .updateSkills)
            #expect(!runner.calls.contains(where: { $0.executable == "/usr/bin/open" }))
        }
    }

    @Test func skillFailureIsRetryable() async throws {
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let skillsCalls = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["agents", "install", "-skills-only"] {
                if skillsCalls.increment() == 1 {
                    return ProcessResult(
                        exitCode: 1,
                        errorOutput: "tara-brokerd: cannot write skill: permission denied\n"
                    )
                }
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore()
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updateFailure?.step == .updateSkills)
        #expect(model.updateFailure?.detail == "tara-brokerd: cannot write skill: permission denied")
        #expect(model.updateNote == nil)
        #expect(model.updateRecord?.nextStep == .updateSkills)
        #expect(runner.calls.count == 5)
        #expect(quit.value == 0)

        await model.retryUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 7)
        #expect(runner.calls[5].arguments == ["agents", "install", "-skills-only"])
        #expect(runner.calls[6].executable == "/usr/bin/open")
        #expect(quit.value == 1)
    }

    @Test func failedRelaunchRetriesOnlyRelaunchAndSingleInstanceWorks() async throws {
        let lockDirectory = FileManager.default.temporaryDirectory
            .appendingPathComponent("tara-update-lock-\(UUID().uuidString)", isDirectory: true)
        let lockPath = lockDirectory.appendingPathComponent("instance.lock")
        guard let instanceLock = SingleInstanceLock(path: lockPath) else {
            Issue.record("could not create the instance lock")
            return
        }
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let openCalls = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if executable == "/usr/bin/open" {
                if openCalls.increment() == 1 {
                    return ProcessResult(exitCode: 1, errorOutput: "could not launch\n")
                }
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore(),
            instanceLock: instanceLock
        )
        let quit = UpdateCounter()
        model.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await model.refreshStatus()
        await model.startUpdate()

        #expect(model.updateFailure?.step == .relaunch)
        #expect(model.updateFailure?.detail == "could not launch")
        #expect(model.updateRecord?.nextStep == .relaunch)
        #expect(runner.calls.count == 6)
        #expect(quit.value == 0)
        let probeAfterFailure = SingleInstanceLock(path: lockPath)
        #expect(probeAfterFailure == nil)
        probeAfterFailure?.release()

        await model.retryUpdate()

        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.updateRecord == nil)
        #expect(runner.calls.count == 7)
        #expect(runner.calls[6].executable == "/usr/bin/open")
        #expect(runner.calls[6].arguments == ["-n", "/opt/homebrew/opt/tara-broker/Tara.app"])
        #expect(quit.value == 1)
        let newInstanceLock = SingleInstanceLock(path: lockPath)
        #expect(newInstanceLock != nil)
        newInstanceLock?.release()
        try? FileManager.default.removeItem(at: lockDirectory)
    }

    @Test func secondClickWhileRunningDoesNothing() async throws {
        let gate = AsyncGate()
        defer {
            gate.open()
        }
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let updateCalls = UpdateCounter()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["update"] {
                _ = updateCalls.increment()
                await gate.wait()
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore()
        )
        await model.refreshStatus()

        let first = Task {
            await model.startUpdate()
        }
        let started = await waitFor { updateCalls.value == 1 }
        #expect(started)
        await model.startUpdate()
        await model.retryUpdate()
        #expect(updateCalls.value == 1)
        #expect(runner.calls.count == 1)

        gate.open()
        await first.value
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(runner.calls.count == 6)
    }

    @Test func unfinishedUpdateIsSavedInUserDefaultsAndClearedOnSuccess() async throws {
        let suite = "tara-update-test-\(UUID().uuidString)"
        guard let defaults = UserDefaults(suiteName: suite) else {
            Issue.record("could not open test defaults")
            return
        }
        defer {
            defaults.removePersistentDomain(forName: suite)
        }
        let store = UserDefaultsUpdateStateStore(
            defaults: defaults,
            key: "test.update",
            noteKey: "test.updateNote"
        )
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        let captured = UpdateRecordBox()
        let runner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["upgrade", "tara-broker"] {
                captured.set(store.load())
                return ProcessResult(exitCode: 1, errorOutput: "upgrade failed\n")
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(broker: broker, runner: runner, store: store)
        await model.refreshStatus()
        await model.startUpdate()

        #expect(captured.value == UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .brewUpgrade
        ))
        #expect(model.updateFailure?.step == .brewUpgrade)
        #expect(store.load() == UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .brewUpgrade
        ))
        #expect(defaults.data(forKey: "test.update") != nil)

        broker.setRunning(false)
        broker.setAbout(makeAbout(version: "v1.2.0", latest: "v1.2.0", newer: false))
        let nextRunner = UpdateFakeRunner { executable, arguments, _ in
            if arguments == ["services", "restart", "tara-broker"] {
                broker.setRunning(true)
                return ProcessResult(exitCode: 0)
            }
            return standardUpdateResult(executable: executable, arguments: arguments)
        }
        let reopenedStore = UserDefaultsUpdateStateStore(
            defaults: defaults,
            key: "test.update",
            noteKey: "test.updateNote"
        )
        let reopened = makeUpdateModel(
            broker: broker,
            runner: nextRunner,
            store: reopenedStore
        )
        #expect(reopened.hasUnfinishedUpdate)
        #expect(reopened.updateRecord == UpdateRecord(
            startingVersion: "v1.0.0",
            targetVersion: "v1.2.0",
            nextStep: .brewUpgrade
        ))
        await reopened.refreshStatus()
        #expect(!reopened.brokerRunning)
        #expect(reopened.availableVersion == nil)
        let quit = UpdateCounter()
        reopened.setOnQuitAfterRelaunch {
            _ = quit.increment()
        }

        await reopened.retryUpdate()

        #expect(nextRunner.calls.count == 5)
        #expect(nextRunner.calls[0].arguments == ["upgrade", "tara-broker"])
        #expect(nextRunner.calls[1].arguments == ["version"])
        #expect(nextRunner.calls[2].arguments == ["services", "restart", "tara-broker"])
        #expect(nextRunner.calls[3].arguments == ["agents", "install", "-skills-only"])
        #expect(nextRunner.calls[4].executable == "/usr/bin/open")
        #expect(reopened.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(reopened.updateRecord == nil)
        #expect(store.load() == nil)
        #expect(defaults.data(forKey: "test.update") == nil)
        #expect(quit.value == 1)
    }

    @Test func stalledSocketDeadlineClosesSocketAndKeepsRetryAvailable() async throws {
        let servicesCalls = UpdateCounter()
        let closed = UpdateCounter()
        let stalledReached = TestFlag()
        let broker = try makeStalledProbeBroker(
            servicesCalls: servicesCalls,
            closed: closed,
            stalledReached: stalledReached,
            peerCloseTimeout: 5.0
        )
        defer { broker.stop() }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 0.2,
            loginTimeout: 1.0
        )
        let model = makeSocketUpdateModel(
            client: client,
            runner: UpdateFakeRunner { executable, arguments, _ in
                standardUpdateResult(executable: executable, arguments: arguments)
            },
            store: MemoryUpdateStore(),
            updateProbeTimeout: 2.0
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        await model.startUpdate()
        #expect(stalledReached.isSet)

        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.detail == "The broker did not respond after the restart.")
        #expect(!model.brokerRunning)
        #expect(model.statusMessage == "The broker did not respond.")
        #expect(model.updateRecord?.nextStep == .restartBroker)
        let socketClosed = await waitFor { closed.value == 1 }
        #expect(socketClosed)

        await model.retryUpdate()
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.brokerRunning)
        #expect(model.rows.map(\.service) == ["health"])
    }

    @Test func probeTimerFiresFirstClosesSocketAndKeepsRetryAvailable() async throws {
        let servicesCalls = UpdateCounter()
        let closed = UpdateCounter()
        let stalledReached = TestFlag()
        let broker = try makeStalledProbeBroker(
            servicesCalls: servicesCalls,
            closed: closed,
            stalledReached: stalledReached,
            peerCloseTimeout: 8.0
        )
        defer { broker.stop() }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 30.0,
            loginTimeout: 1.0
        )
        let model = makeSocketUpdateModel(
            client: client,
            runner: UpdateFakeRunner { executable, arguments, _ in
                standardUpdateResult(executable: executable, arguments: arguments)
            },
            store: MemoryUpdateStore(),
            updateProbeTimeout: 2.0
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        await model.startUpdate()
        #expect(stalledReached.isSet)

        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.detail == "The broker did not respond after the restart.")
        #expect(!model.brokerRunning)
        #expect(model.statusMessage == "The broker did not respond.")
        #expect(model.updateRecord?.nextStep == .restartBroker)
        let socketClosed = await waitFor { closed.value == 1 }
        #expect(socketClosed)

        await model.retryUpdate()
        #expect(model.updatePhase == .finished(installedVersion: "1.2.0", skillsSkipped: false))
        #expect(model.rows.map(\.service) == ["health"])
    }

    @Test func refusedRestartProbeStaysNotRunning() async throws {
        let servicesBody = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T18:40:00Z","last_error":"","reason":"","offers":[]}]"#
        let aboutBody = #"{"version":"v1.0.0","latest":"v1.2.0","newer":true,"dashboard_url":"http://127.0.0.1:8788/"}"#
        let broker = try FakeBroker { request, connection in
            if request.method == "GET" && request.target == "/v1/services" {
                connection.sendJSON(status: 200, body: servicesBody)
            } else if request.method == "GET" && request.target == "/v1/about" {
                connection.sendJSON(status: 200, body: aboutBody)
            } else {
                connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
            }
        }
        defer { broker.stop() }
        let client = ControlSocketClient(
            socketPath: broker.socketPath,
            requestTimeout: 0.5,
            loginTimeout: 1.0
        )
        let model = makeSocketUpdateModel(
            client: client,
            runner: UpdateFakeRunner { executable, arguments, _ in
                standardUpdateResult(executable: executable, arguments: arguments)
            },
            store: MemoryUpdateStore(),
            updateWait: { _ in },
            updateProbeTimeout: 1.0
        )

        await model.refreshStatus()
        #expect(model.brokerRunning)
        broker.stop()
        let refusing = try RefusingSocket(path: broker.socketPath)
        defer { refusing.stop() }

        await model.startUpdate()
        #expect(model.updateFailure?.step == .restartBroker)
        #expect(model.updateFailure?.detail == "The broker was not running after the restart.")
        #expect(!model.brokerRunning)
        #expect(model.statusMessage == "The broker is not running.")
        #expect(model.updateRecord?.nextStep == .restartBroker)
    }

    @Test func olderPollAboutDelayedUntilAfterFailedProbeDoesNotRestoreRows() async throws {
        let aboutGate = AsyncGate()
        let servicesGate = AsyncGate()
        defer {
            aboutGate.open()
            servicesGate.open()
        }
        let broker = UpdateBrokerBox(
            running: true,
            about: makeAbout(version: "v1.0.0", latest: "v1.2.0", newer: true)
        )
        broker.setServices([
            makeService(
                service: "health",
                title: "Terviseportaal",
                state: "connected",
                expiresAt: "2026-12-15T18:40:00Z"
            ),
        ])
        let runner = UpdateFakeRunner { executable, arguments, _ in
            standardUpdateResult(executable: executable, arguments: arguments)
        }
        let model = makeUpdateModel(
            broker: broker,
            runner: runner,
            store: MemoryUpdateStore(),
            updateProbeTimeout: 0.05
        )

        await model.refreshStatus()
        #expect(model.rows.first?.kind == .connected)
        #expect(broker.aboutCalls == 1)

        broker.setAboutGate(aboutGate)
        let older = Task {
            await model.refreshStatus()
        }
        var ready = await waitFor { broker.servicesCalls >= 2 && broker.aboutCalls >= 2 }
        #expect(ready)

        broker.setServicesGate(servicesGate)
        let update = Task {
            await model.startUpdate()
        }
        ready = await waitFor { model.updateFailure?.step == .restartBroker }
        #expect(ready)
        #expect(!model.brokerRunning)
        #expect(model.rows.isEmpty)
        #expect(model.statusMessage == "The broker did not respond.")

        aboutGate.open()
        await older.value
        await update.value
        #expect(!model.brokerRunning)
        #expect(model.rows.isEmpty)
        #expect(model.statusMessage == "The broker did not respond.")
        #expect(model.updateRecord?.nextStep == .restartBroker)
    }

    @Test func singleInstanceLockReleasesAndReacquires() {
        let directory = FileManager.default.temporaryDirectory
            .appendingPathComponent("tara-update-lock-unit-\(UUID().uuidString)", isDirectory: true)
        let path = directory.appendingPathComponent("instance.lock")
        guard let first = SingleInstanceLock(path: path) else {
            Issue.record("could not create the first lock")
            return
        }
        #expect(SingleInstanceLock(path: path) == nil)
        first.release()
        guard let second = SingleInstanceLock(path: path) else {
            Issue.record("could not acquire the lock after release")
            return
        }
        #expect(!first.reacquire())
        second.release()
        #expect(first.reacquire())
        first.release()
        try? FileManager.default.removeItem(at: directory)
    }
}

private struct UpdateProcessCall: Equatable, Sendable {
    let executable: String
    let arguments: [String]
    let environment: [String: String]
}

private final class UpdateFakeRunner: ProcessRunning, @unchecked Sendable {
    private let lock = NSLock()
    private var _calls: [UpdateProcessCall] = []
    private let handler: @Sendable (String, [String], [String: String]) async -> ProcessResult

    init(
        handler: @escaping @Sendable (String, [String], [String: String]) async -> ProcessResult
    ) {
        self.handler = handler
    }

    var calls: [UpdateProcessCall] {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _calls
    }

    func run(
        executable: String,
        arguments: [String],
        environment: [String: String]
    ) async -> ProcessResult {
        lock.lock()
        _calls.append(UpdateProcessCall(
            executable: executable,
            arguments: arguments,
            environment: environment
        ))
        lock.unlock()
        return await handler(executable, arguments, environment)
    }
}

private final class UpdateFakeURLOpener: URLOpener, @unchecked Sendable {
    func open(_ url: URL) {}
}

private final class MemoryUpdateStore: UpdateStateStore, @unchecked Sendable {
    private let lock = NSLock()
    private var _record: UpdateRecord?
    private var _note: String?

    init(record: UpdateRecord? = nil, note: String? = nil) {
        _record = record
        _note = note
    }

    func load() -> UpdateRecord? {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _record
    }

    func save(_ record: UpdateRecord?) {
        lock.lock()
        _record = record
        lock.unlock()
    }

    func loadNote() -> String? {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _note
    }

    func saveNote(_ note: String?) {
        lock.lock()
        _note = note
        lock.unlock()
    }

    var record: UpdateRecord? {
        return load()
    }

    var storedNote: String? {
        return loadNote()
    }
}

private final class UpdateBrokerBox: BrokerStatusClient, @unchecked Sendable {
    private let lock = NSLock()
    private var _running: Bool
    private var _about: About?
    private var _services: [ServiceStatus] = []
    private var _servicesGate: AsyncGate?
    private var _aboutGate: AsyncGate?
    private var _servicesCalls = 0
    private var _aboutCalls = 0

    init(running: Bool, about: About?) {
        _running = running
        _about = about
    }

    func setServices(_ value: [ServiceStatus]) {
        lock.lock()
        _services = value
        lock.unlock()
    }

    func setServicesGate(_ gate: AsyncGate?) {
        lock.lock()
        _servicesGate = gate
        lock.unlock()
    }

    func setAboutGate(_ gate: AsyncGate?) {
        lock.lock()
        _aboutGate = gate
        lock.unlock()
    }

    var servicesCalls: Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _servicesCalls
    }

    var aboutCalls: Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _aboutCalls
    }

    func setRunning(_ value: Bool) {
        lock.lock()
        _running = value
        lock.unlock()
    }

    func setAbout(_ value: About?) {
        lock.lock()
        _about = value
        lock.unlock()
    }

    func services() async throws -> [ServiceStatus] {
        lock.lock()
        _servicesCalls += 1
        let running = _running
        let gate = _servicesGate
        let values = _services
        lock.unlock()
        if !running {
            throw ControlError.brokerNotRunning
        }
        if let gate {
            await gate.wait()
        }
        return values
    }

    func about() async throws -> About? {
        lock.lock()
        _aboutCalls += 1
        let running = _running
        let value = _about
        let gate = _aboutGate
        lock.unlock()
        if !running {
            throw ControlError.brokerNotRunning
        }
        if let gate {
            await gate.wait()
        }
        return value
    }

    func beginLogin(service: String, method: String?, binding: String?) async throws -> String {
        return "attempt-1"
    }

    func events(service: String, attemptID: String?) -> AsyncThrowingStream<LoginEvent, Error> {
        return AsyncThrowingStream<LoginEvent, Error> { continuation in
            continuation.finish()
        }
    }

    func cancelLogin(service: String, attemptID: String) async throws {}
}

private final class UpdateCounter: @unchecked Sendable {
    private let lock = NSLock()
    private var _value = 0

    var value: Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        return _value
    }

    @discardableResult
    func increment() -> Int {
        lock.lock()
        defer {
            lock.unlock()
        }
        _value += 1
        return _value
    }
}

private final class UpdateRecordBox: @unchecked Sendable {
    private let lock = NSLock()
    private var stored: UpdateRecord?

    func set(_ newValue: UpdateRecord?) {
        lock.lock()
        stored = newValue
        lock.unlock()
    }

    var value: UpdateRecord? {
        lock.lock()
        defer {
            lock.unlock()
        }
        return stored
    }
}

private func standardUpdateResult(
    executable: String,
    arguments: [String],
    versionOutput: String = "tara-brokerd v1.2.0\n",
    skillsResult: ProcessResult = ProcessResult(exitCode: 0),
    openResult: ProcessResult = ProcessResult(exitCode: 0)
) -> ProcessResult {
    if arguments == ["update"] {
        return ProcessResult(exitCode: 0)
    }
    if arguments == ["upgrade", "tara-broker"] {
        return ProcessResult(exitCode: 0)
    }
    if arguments == ["version"] {
        return ProcessResult(exitCode: 0, output: versionOutput)
    }
    if arguments == ["services", "restart", "tara-broker"] {
        return ProcessResult(exitCode: 0)
    }
    if arguments == ["agents", "install", "-skills-only"] {
        return skillsResult
    }
    if executable == "/usr/bin/open" {
        return openResult
    }
    return ProcessResult(exitCode: 127, errorOutput: "unexpected command")
}

private func makeStalledProbeBroker(
    servicesCalls: UpdateCounter,
    closed: UpdateCounter,
    stalledReached: TestFlag? = nil,
    peerCloseTimeout: TimeInterval = 5.0
) throws -> FakeBroker {
    let servicesBody = #"[{"service":"health","title":"Terviseportaal","state":"connected","expires_at":"2026-12-15T18:40:00Z","last_error":"","reason":"","offers":[]}]"#
    let aboutBody = #"{"version":"v1.0.0","latest":"v1.2.0","newer":true,"dashboard_url":"http://127.0.0.1:8788/"}"#
    return try FakeBroker { request, connection in
        if request.method == "GET" && request.target == "/v1/services" {
            let call = servicesCalls.increment()
            if call == 2 {
                stalledReached?.set()
                if connection.waitForPeerClose(timeout: peerCloseTimeout) {
                    closed.increment()
                }
                return
            }
            connection.sendJSON(status: 200, body: servicesBody)
            return
        }
        if request.method == "GET" && request.target == "/v1/about" {
            connection.sendJSON(status: 200, body: aboutBody)
            return
        }
        connection.sendJSON(status: 404, reason: "Not Found", body: #"{"error":"unexpected"}"#)
    }
}

private func makeSocketUpdateModel(
    client: any BrokerStatusClient,
    runner: UpdateFakeRunner,
    store: any UpdateStateStore,
    updateWait: (@Sendable (TimeInterval) async -> Void)? = nil,
    updateProbeTimeout: TimeInterval = 2
) -> MenuBarViewModel {
    let directory = FileManager.default.temporaryDirectory
        .appendingPathComponent("tara-update-socket-\(UUID().uuidString)", isDirectory: true)
    try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    return MenuBarViewModel(
        client: client,
        opener: UpdateFakeURLOpener(),
        processRunner: runner,
        stateDirectory: directory,
        pollInterval: 3600,
        fileExists: { $0 == "/opt/homebrew/bin/brew" },
        updateStore: store,
        updateWait: updateWait,
        updateProbeTimeout: updateProbeTimeout,
        environment: [
            "PATH": "/usr/bin:/bin",
            "HOME": "/Users/tester",
        ]
    )
}

private func makeUpdateModel(
    broker: UpdateBrokerBox,
    runner: UpdateFakeRunner,
    store: any UpdateStateStore,
    instanceLock: SingleInstanceLock? = nil,
    fileExists: @escaping @Sendable (String) -> Bool = { $0 == "/opt/homebrew/bin/brew" },
    updateWait: (@Sendable (TimeInterval) async -> Void)? = nil,
    updateProbeTimeout: TimeInterval = 2,
    environment: [String: String] = [
        "PATH": "/usr/bin:/bin",
        "HOME": "/Users/tester",
    ]
) -> MenuBarViewModel {
    let directory = FileManager.default.temporaryDirectory
        .appendingPathComponent("tara-update-state-\(UUID().uuidString)", isDirectory: true)
    try? FileManager.default.createDirectory(at: directory, withIntermediateDirectories: true)
    return MenuBarViewModel(
        client: broker,
        opener: UpdateFakeURLOpener(),
        processRunner: runner,
        stateDirectory: directory,
        pollInterval: 3600,
        fileExists: fileExists,
        updateStore: store,
        instanceLock: instanceLock,
        updateWait: updateWait,
        updateProbeTimeout: updateProbeTimeout,
        environment: environment
    )
}
