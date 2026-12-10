import Foundation
import HTTPTypes
import HypomnemaAPI
import OpenAPIRuntime
import OpenAPIURLSession

#if canImport(FoundationNetworking)
    import FoundationNetworking
#endif

/// The Client API client the app's calls share: under `api/v1` of one origin, with the kept session's cookie.
enum APIClient {
    static func make(origin: URL, transport: any ClientTransport, cookie: String?) -> Client {
        Client(
            serverURL: origin.appendingPathComponent("api/v1"),
            configuration: Configuration(dateTranscoder: RFC3339DateTranscoder()),
            transport: transport,
            middlewares: cookie.map { [CookieMiddleware(cookie: $0)] } ?? [])
    }

    /// The server's message in an error answer, else its status.
    static func message(_ response: Components.Responses._Error, statusCode: Int) -> String {
        if case .json(let error) = response.body, !error.message.isEmpty { return error.message }
        return "The server answered \(statusCode)."
    }

    /// An ephemeral URLSession that keeps no cookies of its own and follows no redirect, so the session is never sent
    /// to another origin.
    static func defaultTransport() -> URLSessionTransport {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.httpCookieStorage = nil
        configuration.httpShouldSetCookies = false
        configuration.httpCookieAcceptPolicy = .never
        configuration.timeoutIntervalForRequest = 30
        let session = URLSession(configuration: configuration, delegate: NoRedirects(), delegateQueue: nil)
        return URLSessionTransport(configuration: .init(session: session))
    }
}

/// Dates as the control plane writes them: RFC 3339 with fractional seconds when the time has them, as Go's
/// `time.Time` marshals (`RFC3339Nano`, trailing zeros trimmed), and without when it has none. The runtime's default
/// takes only the second form.
struct RFC3339DateTranscoder: DateTranscoder {
    private let fractional = ISO8601DateTranscoder(options: [.withInternetDateTime, .withFractionalSeconds])
    private let whole = ISO8601DateTranscoder()

    func encode(_ date: Date) throws -> String {
        try fractional.encode(date)
    }

    func decode(_ string: String) throws -> Date {
        if let date = try? fractional.decode(string) { return date }
        return try whole.decode(string)
    }
}

private struct CookieMiddleware: ClientMiddleware {
    let cookie: String

    func intercept(
        _ request: HTTPRequest,
        body: HTTPBody?,
        baseURL: URL,
        operationID _: String,
        next: @Sendable (HTTPRequest, HTTPBody?, URL) async throws -> (HTTPResponse, HTTPBody?)
    ) async throws -> (HTTPResponse, HTTPBody?) {
        var request = request
        request.headerFields[.cookie] = cookie
        return try await next(request, body, baseURL)
    }
}

private final class NoRedirects: NSObject, URLSessionTaskDelegate, Sendable {
    func urlSession(
        _: URLSession,
        task _: URLSessionTask,
        willPerformHTTPRedirection _: HTTPURLResponse,
        newRequest _: URLRequest,
        completionHandler: @escaping (URLRequest?) -> Void
    ) {
        completionHandler(nil)
    }
}
