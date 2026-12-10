import Foundation
import XCTest

@testable import HypomnemaKit

final class SavedServersTests: XCTestCase {
    let zm = URL(string: "https://zm.example.com/")!
    let lab = URL(string: "http://127.0.0.1:8765/")!

    func testSavingAnOriginAgainRenamesItInPlace() {
        var servers = SavedServers()
        servers.save(SavedServer(origin: zm, name: nil))
        servers.save(SavedServer(origin: lab, name: "Lab"))
        servers.save(SavedServer(origin: zm, name: "Production"))
        XCTAssertEqual(servers.list.map(\.origin), [zm, lab])
        XCTAssertEqual(servers.list.map(\.title), ["Production", "Lab"])
    }

    func testAServerWithoutANameIsTitledByItsHostAndPort() {
        XCTAssertEqual(SavedServer(origin: zm, name: "  ").title, "zm.example.com")
        XCTAssertEqual(SavedServer(origin: lab, name: nil).title, "127.0.0.1:8765")
    }

    func testRemovingTheCurrentServerLeavesNoneCurrent() {
        var servers = SavedServers()
        servers.save(SavedServer(origin: zm, name: nil))
        servers.save(SavedServer(origin: lab, name: nil))
        servers.current = lab
        servers.remove(zm)
        XCTAssertEqual(servers.current, lab)
        servers.remove(lab)
        XCTAssertNil(servers.current)
        XCTAssertTrue(servers.list.isEmpty)
    }

    func testTheListSurvivesItsData() throws {
        var servers = SavedServers()
        servers.save(SavedServer(origin: zm, name: "Production"))
        servers.current = zm
        XCTAssertEqual(SavedServers(data: try servers.data()), servers)
        XCTAssertEqual(SavedServers(data: Data("not json".utf8)), SavedServers())
    }
}
