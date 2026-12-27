import Foundation

/// A web page is the only input the Share extension can hand to Quick
/// Capture. The receiver revalidates the entire URL before using it.
public enum SharedPage {
    public static func request(_ page: URL, appID: String) -> URL? {
        guard valid(page), !appID.isEmpty else { return nil }
        var request = URLComponents()
        request.scheme = appID + ".share"
        request.host = "page"
        request.queryItems = [URLQueryItem(name: "url", value: page.absoluteString)]
        return request.url
    }

    public static func read(_ request: URL, appID: String) -> URL? {
        guard request.absoluteString.utf8.count <= 8192,
            let parts = URLComponents(url: request, resolvingAgainstBaseURL: false),
            parts.scheme == appID + ".share", parts.host == "page", parts.path.isEmpty, parts.fragment == nil,
            parts.user == nil, parts.password == nil, parts.port == nil,
            let query = parts.queryItems, query.count == 1, query.first?.name == "url",
            let text = query.first?.value, let page = URL(string: text, encodingInvalidCharacters: false),
            valid(page)
        else { return nil }
        return page
    }

    private static func valid(_ page: URL) -> Bool {
        guard let scheme = page.scheme?.lowercased(), scheme == "https" || scheme == "http",
            let host = page.host(), !host.isEmpty, page.user() == nil, page.password() == nil,
            page.absoluteString.utf8.count <= 2048
        else { return false }
        return true
    }
}
