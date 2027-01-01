import Foundation
import TasklineKit

enum MCPLabel {
    static func change(_ item: IPC.MCPChange) -> String {
        let details = [item.change, item.classification, item.reason].compactMap { $0 }.map(text)
        return ([item.name] + details).joined(separator: " · ")
    }
    static func text(_ value: String) -> String {
        switch value {
        case "ready": String(localized: "Ready")
        case "unchecked": String(localized: "Not checked yet")
        case "unavailable": String(localized: "Unavailable")
        case "unconfigured": String(localized: "Not configured")
        case "disconnected": String(localized: "Disconnected")
        case "authorization_failed": String(localized: "Authorization failed")
        case "authorization_required": String(localized: "Authorization required")
        case "client_information_required": String(localized: "Enter your OAuth client details")
        case "catalog": String(localized: "Catalog")
        case "annotation": String(localized: "Server annotation")
        case "user": String(localized: "Your setting")
        case "annotations_narrowed": String(localized: "Server permissions changed")
        case "incompatible_schema": String(localized: "Incompatible tool parameters")
        case "catalog_removed": String(localized: "Removed from catalog")
        case "added": String(localized: "Added")
        case "changed": String(localized: "Changed")
        case "removed": String(localized: "Removed")
        case "returned": String(localized: "Restored")
        case "reclassified": String(localized: "Permission changed")
        case "read": String(localized: "Read")
        case "write": String(localized: "Write")
        case "off": String(localized: "Off")
        default: value
        }
    }
}
