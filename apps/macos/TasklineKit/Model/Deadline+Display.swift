import Foundation

extension IPC.Deadline {
    /// The zone the deadline is shown in: its own, or this Mac's when the
    /// system does not know that zone.
    public var shownTimeZone: TimeZone { timeZone.flatMap(TimeZone.init(identifier:)) ?? .current }

    /// The deadline as a list shows it, in its own zone: the day of a date,
    /// and the day and time of a datetime. Nil for none and for a date the
    /// app cannot read.
    public func shortText(locale: Locale = .current, calendar: Calendar = .current) -> String? {
        var calendar = calendar
        calendar.timeZone = shownTimeZone
        switch kind {
        case .noDeadline:
            return nil
        case .date:
            guard let date, let day = Self.noon(of: date, in: shownTimeZone) else { return nil }
            let style = Date.FormatStyle(
                date: .abbreviated, time: .omitted, locale: locale, calendar: calendar, timeZone: shownTimeZone)
            return day.formatted(style)
        case .datetime:
            guard let at else { return nil }
            let style = Date.FormatStyle(
                date: .abbreviated, time: .shortened, locale: locale, calendar: calendar, timeZone: shownTimeZone)
            return at.date.formatted(style)
        }
    }

    /// Noon of the day YYYY-MM-DD in zone, an instant whose day is that
    /// day in every calendar shown in that zone.
    static func noon(of text: String, in zone: TimeZone) -> Date? {
        let parts = text.split(separator: "-", omittingEmptySubsequences: false)
        guard parts.count == 3, let year = Int(parts[0]), let month = Int(parts[1]), let day = Int(parts[2]) else {
            return nil
        }
        var gregorian = Calendar(identifier: .gregorian)
        gregorian.timeZone = zone
        let components = DateComponents(year: year, month: month, day: day, hour: 12)
        guard components.isValidDate(in: gregorian) else { return nil }
        return gregorian.date(from: components)
    }
}
