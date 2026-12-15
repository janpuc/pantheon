import CoreGraphics
import Foundation
import ImageIO
import Vision

#if canImport(AppKit)
import AppKit
#endif

#if canImport(FoundationModels)
import FoundationModels
#endif

public typealias PantheonAppleChunkCB = @convention(c) (UnsafeMutableRawPointer?, UnsafePointer<CChar>?, Int32) -> Void

private final class TaskRegistry: @unchecked Sendable {
    static let shared = TaskRegistry()
    private let lock = NSLock()
    private var tasks: [UInt64: Task<Void, Never>] = [:]

    func set(_ id: UInt64, task: Task<Void, Never>) {
        lock.lock()
        tasks[id] = task
        lock.unlock()
    }

    func remove(_ id: UInt64) {
        lock.lock()
        tasks.removeValue(forKey: id)
        lock.unlock()
    }

    func cancel(_ id: UInt64) {
        lock.lock()
        let task = tasks.removeValue(forKey: id)
        lock.unlock()
        task?.cancel()
    }
}

private struct ChunkCallbackBox: @unchecked Sendable {
    let cb: PantheonAppleChunkCB
    let ctx: UnsafeMutableRawPointer?

    func emit(_ text: String, isFinal: Bool) {
        text.withCString { cstr in
            cb(ctx, cstr, isFinal ? 1 : 0)
        }
    }
}

private final class ResultBox: @unchecked Sendable {
    private let lock = NSLock()
    private var code: Int32 = 1
    private var output: String = ""

    func finish(code: Int32, output: String) {
        lock.lock()
        self.code = code
        self.output = output
        lock.unlock()
    }

    func read() -> (Int32, String) {
        lock.lock()
        defer { lock.unlock() }
        return (code, output)
    }
}

private func writeCString(_ value: String, to buf: UnsafeMutablePointer<CChar>?, cap: Int32) {
    guard let buf = buf, cap > 0 else { return }
    let maxBytes = Int(cap) - 1
    let utf8 = Array(value.utf8)
    let count = min(utf8.count, maxBytes)
    for i in 0..<count {
        buf[i] = CChar(bitPattern: utf8[i])
    }
    buf[count] = 0
}

private func readCString(_ ptr: UnsafePointer<CChar>?) -> String {
    guard let ptr = ptr else { return "" }
    return String(cString: ptr)
}

private func encodeJSON<T: Encodable>(_ value: T) -> String {
    let enc = JSONEncoder()
    guard let data = try? enc.encode(value), let str = String(data: data, encoding: .utf8) else {
        return "{}"
    }
    return str
}

private struct PrewarmPayload: Decodable {
    let project_id: String?
    let local_dir: String?
    let git_branch: String?
    let recent_files: [String]?
    let last_reply: String?
    let last_local_cmd: String?
    let ocr_context: String?
}

private struct CompletePayload: Decodable {
    let project_id: String?
    let prefix: String
    let mode: String?
    let local_dir: String?
    let git_branch: String?
    let recent_files: [String]?
    let last_reply: String?
    let last_local_cmd: String?
    let ocr_context: String?
}

private struct NextStepPayload: Decodable {
    let project_id: String?
    let last_prompt: String?
    let last_reply: String?
    let local_dir: String?
    let git_branch: String?
    let recent_files: [String]?
    let last_local_cmd: String?
}

private struct ClassifyCmdPayload: Decodable {
    let command: String
    let cwd: String?
}

private struct TriageOutputPayload: Decodable {
    let command: String
    let exit_code: Int
    let output: String
}

private struct TabTitlePayload: Decodable {
    let prompt: String
    let reply_snippet: String
    let project: String?
}

#if canImport(FoundationModels)
@available(macOS 26.0, *)
@Generable
private struct InlineCompletion {
    @Guide(description: "The complete single-line draft starting with the exact user draft prefix verbatim, extended naturally by 3 to 10 words")
    var text: String
}

@available(macOS 26.0, *)
private func completionInstructions(for mode: String) -> String {
    if mode == "command" {
        return """
        Complete the user's partial single-line shell command into one common, runnable shell command grounded in the workspace context.
        Always start the text field with the exact Draft prefix verbatim (never drop, change, or replace the starting letters).
        Never emit placeholders, markdown, quotes, or meta commentary.
        Examples:
        Draft: "g" -> "git status -sb"
        Draft: "c" -> "chezmoi diff"
        Draft: "kubectl get p" -> "kubectl get pods -A"
        """
    }
    return """
    You are predicting the developer's NEXT prompt or question typed into an AI coding assistant composer.
    Complete the partial single-line developer draft into one natural, actionable prompt or question (4 to 14 words total) grounded in the workspace, branch, and recent context.
    Always start the text field with the exact Draft prefix verbatim (never drop, change, or replace the starting letters).
    NEVER summarize or parrot prior assistant bullet points, NEVER emit "Label: ..." notes, NEVER answer the prompt, and NEVER output meta commentary.
    Examples:
    Draft: "P" -> "Please summarize the latest changes"
    Draft: "Pl" -> "Please check the git diff before committing"
    Draft: "T" -> "Tell me what changed on this branch"
    Draft: "c" -> "check the pod logs in the ai namespace"
    Draft: "why is the ingress " -> "why is the ingress returning 502"
    """
}

@available(macOS 26.0, *)
@Generable
private struct NextStepSuggestion {
    @Guide(description: "One short 2 to 5 word follow-up action the developer would type next, lowercase, no punctuation")
    var chip: String
}

@available(macOS 26.0, *)
@Generable
private struct CommandRiskResult {
    @Guide(description: "Exactly one of: read-only, mutating, destructive")
    var risk: String
    @Guide(description: "A concise 3 to 6 word plain English summary of what the shell command does")
    var gloss: String
}

@available(macOS 26.0, *)
@Generable
private struct CommandTriageResult {
    @Guide(description: "Root cause of the command failure in 12 words or fewer, naming the file or symbol if shown")
    var summary: String
}

@available(macOS 26.0, *)
@Generable
private struct TabTitleResult {
    @Guide(description: "A concise 2 to 4 word terminal tab title for this conversation, no punctuation or quotes")
    var title: String
}

@available(macOS 26.0, *)
private actor WarmSessionManager {
    static let shared = WarmSessionManager()
    private var completionSession: LanguageModelSession?
    private var completionMode: String = ""

    private func makeModel() -> SystemLanguageModel {
        SystemLanguageModel(useCase: .general, guardrails: .permissiveContentTransformations)
    }

    func prewarm(prefix: String) {
        let model = makeModel()
        guard case .available = model.availability else { return }
        let mode = "normal"
        let instructions = completionInstructions(for: mode)
        let session = LanguageModelSession(model: model, instructions: instructions)
        if !prefix.isEmpty {
            session.prewarm(promptPrefix: Prompt(prefix))
        } else {
            session.prewarm()
        }
        self.completionSession = session
        self.completionMode = mode
    }

    func freshCompletionSession(mode: String, instructions: String) -> LanguageModelSession {
        if let warm = completionSession, completionMode == mode {
            completionSession = nil
            completionMode = ""
            return warm
        }
        return LanguageModelSession(model: makeModel(), instructions: instructions)
    }

    func makeStructuredSession(instructions: String) -> LanguageModelSession {
        LanguageModelSession(model: makeModel(), instructions: instructions)
    }
}
#endif

@_cdecl("pantheon_apple_availability")
public func pantheon_apple_availability(_ reasonBuf: UnsafeMutablePointer<CChar>?, _ reasonCap: Int32) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        switch SystemLanguageModel.default.availability {
        case .available:
            writeCString("available", to: reasonBuf, cap: reasonCap)
            return 1
        case .unavailable(let reason):
            switch reason {
            case .deviceNotEligible:
                writeCString("device not eligible for Apple Intelligence", to: reasonBuf, cap: reasonCap)
            case .appleIntelligenceNotEnabled:
                writeCString("Apple Intelligence disabled in System Settings", to: reasonBuf, cap: reasonCap)
            case .modelNotReady:
                writeCString("Apple Intelligence model assets downloading or not ready", to: reasonBuf, cap: reasonCap)
            @unknown default:
                writeCString("Apple Intelligence unavailable", to: reasonBuf, cap: reasonCap)
            }
            return 0
        }
    } else {
        writeCString("macOS 26+ required for Apple FoundationModels", to: reasonBuf, cap: reasonCap)
        return 0
    }
    #else
    writeCString("built without FoundationModels SDK", to: reasonBuf, cap: reasonCap)
    return 0
    #endif
}

@_cdecl("pantheon_apple_vision_available")
public func pantheon_apple_vision_available() -> Int32 {
    return 1
}

@_cdecl("pantheon_apple_prewarm")
public func pantheon_apple_prewarm(_ contextJSON: UnsafePointer<CChar>?) {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(contextJSON)
        Task.detached(priority: .utility) {
            var parts: [String] = []
            if let data = raw.data(using: .utf8),
               let payload = try? JSONDecoder().decode(PrewarmPayload.self, from: data) {
                if let p = payload.project_id, !p.isEmpty { parts.append("Project: \(p)") }
                if let d = payload.local_dir, !d.isEmpty { parts.append("Workspace: \(d)") }
                if let b = payload.git_branch, !b.isEmpty { parts.append("Branch: \(b)") }
                if let r = payload.last_reply, !r.isEmpty { parts.append("Last reply: \(String(r.prefix(320)))") }
                if let c = payload.last_local_cmd, !c.isEmpty { parts.append("Last command: \(String(c.prefix(160)))") }
                if let o = payload.ocr_context, !o.isEmpty { parts.append("Screen text: \(String(o.prefix(240)))") }
            }
            await WarmSessionManager.shared.prewarm(prefix: parts.joined(separator: "\n"))
        }
    }
    #endif
}

@_cdecl("pantheon_apple_cancel")
public func pantheon_apple_cancel(_ tokenID: UInt64) {
    TaskRegistry.shared.cancel(tokenID)
}

@_cdecl("pantheon_apple_stream_complete")
public func pantheon_apple_stream_complete(
    _ tokenID: UInt64,
    _ reqJSON: UnsafePointer<CChar>?,
    _ cb: PantheonAppleChunkCB?,
    _ userCtx: UnsafeMutableRawPointer?,
    _ errBuf: UnsafeMutablePointer<CChar>?,
    _ errCap: Int32
) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(reqJSON)
        guard let data = raw.data(using: .utf8),
              let req = try? JSONDecoder().decode(CompletePayload.self, from: data) else {
            writeCString("invalid completion request json", to: errBuf, cap: errCap)
            return 1
        }
        let cbBox = cb.map { ChunkCallbackBox(cb: $0, ctx: userCtx) }
        let sema = DispatchSemaphore(value: 0)
        let box = ResultBox()

        let task = Task.detached(priority: .userInitiated) {
            defer {
                TaskRegistry.shared.remove(tokenID)
                sema.signal()
            }
            let mode = (req.mode ?? "normal").lowercased() == "command" ? "command" : "normal"
            let instructions = completionInstructions(for: mode)

            var ctxLines: [String] = []
            if let p = req.project_id, !p.isEmpty { ctxLines.append("Project: \(p)") }
            if let d = req.local_dir, !d.isEmpty { ctxLines.append("Workspace: \(d)") }
            if let b = req.git_branch, !b.isEmpty { ctxLines.append("Branch: \(b)") }
            if let files = req.recent_files, !files.isEmpty { ctxLines.append("Files: \(files.prefix(6).joined(separator: ", "))") }
            if let cmd = req.last_local_cmd, !cmd.isEmpty { ctxLines.append("Last command: \(String(cmd.prefix(160)))") }
            if mode != "command" {
                if let rep = req.last_reply, !rep.isEmpty { ctxLines.append("Recent reply: \(String(rep.prefix(320)))") }
                if let ocr = req.ocr_context, !ocr.isEmpty { ctxLines.append("Attached screenshot text: \(String(ocr.prefix(240)))") }
            }

            let prefix = req.prefix
            let lcPrefix = prefix.lowercased()
            let prompt = (ctxLines.isEmpty ? "" : ctxLines.joined(separator: "\n") + "\n\n") + "Draft: \"\(prefix)\"\nReturn the completed single-line draft starting with \"\(prefix)\" verbatim."
            let session = await WarmSessionManager.shared.freshCompletionSession(mode: mode, instructions: instructions)
            let opts = GenerationOptions(sampling: .greedy, maximumResponseTokens: 28)

            do {
                var emittedSuffix = ""
                var finalValidSuffix = ""
                var anchored = false
                let stream = session.streamResponse(to: prompt, generating: InlineCompletion.self, options: opts)
                for try await snapshot in stream {
                    if Task.isCancelled {
                        box.finish(code: 2, output: "cancelled")
                        return
                    }
                    guard let rawText = snapshot.content.text, !rawText.isEmpty else {
                        continue
                    }
                    let normalized = rawText.replacingOccurrences(of: "\r\n", with: "\n")
                    let firstLine = normalized.split(separator: "\n", maxSplits: 1, omittingEmptySubsequences: false).first.map(String.init) ?? ""
                    let lcCurrent = firstLine.lowercased()

                    if firstLine.count < prefix.count {
                        if !lcPrefix.hasPrefix(lcCurrent) {
                            cbBox?.emit("", isFinal: true)
                            box.finish(code: 0, output: "")
                            return
                        }
                        continue
                    }
                    if !lcCurrent.hasPrefix(lcPrefix) {
                        cbBox?.emit("", isFinal: true)
                        box.finish(code: 0, output: "")
                        return
                    }

                    anchored = true
                    let suffix = String(firstLine.dropFirst(prefix.count))
                    finalValidSuffix = suffix
                    if suffix.count > emittedSuffix.count, suffix.hasPrefix(emittedSuffix) {
                        let delta = String(suffix.dropFirst(emittedSuffix.count))
                        emittedSuffix = suffix
                        if !delta.isEmpty {
                            cbBox?.emit(delta, isFinal: false)
                        }
                    }
                }
                if Task.isCancelled {
                    box.finish(code: 2, output: "cancelled")
                    return
                }
                if anchored && !finalValidSuffix.isEmpty {
                    cbBox?.emit(finalValidSuffix, isFinal: true)
                } else {
                    cbBox?.emit("", isFinal: true)
                }
                box.finish(code: 0, output: "")
            } catch {
                if Task.isCancelled {
                    box.finish(code: 2, output: "cancelled")
                } else {
                    box.finish(code: 1, output: error.localizedDescription)
                }
            }
        }
        TaskRegistry.shared.set(tokenID, task: task)
        sema.wait()
        let (code, errMsg) = box.read()
        if code != 0 {
            writeCString(errMsg, to: errBuf, cap: errCap)
        }
        return code
    }
    #endif
    writeCString("Apple FoundationModels unavailable on this macOS version", to: errBuf, cap: errCap)
    return 1
}

private struct NextStepWire: Encodable {
    let chip: String
}

private struct CommandRiskWire: Encodable {
    let risk: String
    let gloss: String
}

private struct CommandTriageWire: Encodable {
    let summary: String
}

private struct TabTitleWire: Encodable {
    let title: String
}

@_cdecl("pantheon_apple_next_step")
public func pantheon_apple_next_step(_ reqJSON: UnsafePointer<CChar>?, _ outBuf: UnsafeMutablePointer<CChar>?, _ outCap: Int32) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(reqJSON)
        guard let data = raw.data(using: .utf8),
              let req = try? JSONDecoder().decode(NextStepPayload.self, from: data) else {
            return 1
        }
        let sema = DispatchSemaphore(value: 0)
        let box = ResultBox()
        Task.detached(priority: .utility) {
            defer { sema.signal() }
            let session = await WarmSessionManager.shared.makeStructuredSession(
                instructions: "Suggest one concise 2 to 5 word follow-up action the developer will likely take next."
            )
            var lines: [String] = []
            if let p = req.project_id, !p.isEmpty { lines.append("Project: \(p)") }
            if let lp = req.last_prompt, !lp.isEmpty { lines.append("User asked: \(String(lp.prefix(240)))") }
            if let lr = req.last_reply, !lr.isEmpty { lines.append("Assistant replied: \(String(lr.prefix(480)))") }
            if let lc = req.last_local_cmd, !lc.isEmpty { lines.append("Last command: \(String(lc.prefix(160)))") }
            let opts = GenerationOptions(sampling: .greedy, maximumResponseTokens: 20)
            do {
                let resp = try await session.respond(to: lines.joined(separator: "\n"), generating: NextStepSuggestion.self, options: opts)
                box.finish(code: 0, output: encodeJSON(NextStepWire(chip: resp.content.chip)))
            } catch {
                box.finish(code: 1, output: "")
            }
        }
        sema.wait()
        let (code, out) = box.read()
        if code == 0 { writeCString(out, to: outBuf, cap: outCap) }
        return code
    }
    #endif
    return 1
}

@_cdecl("pantheon_apple_classify_cmd")
public func pantheon_apple_classify_cmd(_ reqJSON: UnsafePointer<CChar>?, _ outBuf: UnsafeMutablePointer<CChar>?, _ outCap: Int32) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(reqJSON)
        guard let data = raw.data(using: .utf8),
              let req = try? JSONDecoder().decode(ClassifyCmdPayload.self, from: data) else {
            return 1
        }
        let sema = DispatchSemaphore(value: 0)
        let box = ResultBox()
        Task.detached(priority: .userInitiated) {
            defer { sema.signal() }
            let session = await WarmSessionManager.shared.makeStructuredSession(
                instructions: "Classify a shell command as read-only, mutating, or destructive, and give a <=6 word human gloss."
            )
            let prompt = "Directory: \(req.cwd ?? ".")\nCommand: \(req.command)"
            let opts = GenerationOptions(sampling: .greedy, maximumResponseTokens: 32)
            do {
                let resp = try await session.respond(to: prompt, generating: CommandRiskResult.self, options: opts)
                box.finish(code: 0, output: encodeJSON(CommandRiskWire(risk: resp.content.risk, gloss: resp.content.gloss)))
            } catch {
                box.finish(code: 1, output: "")
            }
        }
        sema.wait()
        let (code, out) = box.read()
        if code == 0 { writeCString(out, to: outBuf, cap: outCap) }
        return code
    }
    #endif
    return 1
}

@_cdecl("pantheon_apple_triage_output")
public func pantheon_apple_triage_output(_ reqJSON: UnsafePointer<CChar>?, _ outBuf: UnsafeMutablePointer<CChar>?, _ outCap: Int32) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(reqJSON)
        guard let data = raw.data(using: .utf8),
              let req = try? JSONDecoder().decode(TriageOutputPayload.self, from: data) else {
            return 1
        }
        let sema = DispatchSemaphore(value: 0)
        let box = ResultBox()
        Task.detached(priority: .utility) {
            defer { sema.signal() }
            let session = await WarmSessionManager.shared.makeStructuredSession(
                instructions: "Summarize the root cause of this failed shell command in 12 words or fewer."
            )
            let snippet = String(req.output.suffix(1800))
            let prompt = "Command: \(req.command)\nExit code: \(req.exit_code)\nOutput:\n\(snippet)"
            let opts = GenerationOptions(sampling: .greedy, maximumResponseTokens: 32)
            do {
                let resp = try await session.respond(to: prompt, generating: CommandTriageResult.self, options: opts)
                box.finish(code: 0, output: encodeJSON(CommandTriageWire(summary: resp.content.summary)))
            } catch {
                box.finish(code: 1, output: "")
            }
        }
        sema.wait()
        let (code, out) = box.read()
        if code == 0 { writeCString(out, to: outBuf, cap: outCap) }
        return code
    }
    #endif
    return 1
}

@_cdecl("pantheon_apple_tab_title")
public func pantheon_apple_tab_title(_ reqJSON: UnsafePointer<CChar>?, _ outBuf: UnsafeMutablePointer<CChar>?, _ outCap: Int32) -> Int32 {
    #if canImport(FoundationModels)
    if #available(macOS 26.0, *) {
        let raw = readCString(reqJSON)
        guard let data = raw.data(using: .utf8),
              let req = try? JSONDecoder().decode(TabTitlePayload.self, from: data) else {
            return 1
        }
        let sema = DispatchSemaphore(value: 0)
        let box = ResultBox()
        Task.detached(priority: .utility) {
            defer { sema.signal() }
            let session = await WarmSessionManager.shared.makeStructuredSession(
                instructions: "Generate a concise 2 to 4 word terminal tab title summarizing this engineering exchange."
            )
            let prompt = "Project: \(req.project ?? "global")\nPrompt: \(String(req.prompt.prefix(240)))\nReply: \(String(req.reply_snippet.prefix(320)))"
            let opts = GenerationOptions(sampling: .greedy, maximumResponseTokens: 16)
            do {
                let resp = try await session.respond(to: prompt, generating: TabTitleResult.self, options: opts)
                box.finish(code: 0, output: encodeJSON(TabTitleWire(title: resp.content.title)))
            } catch {
                box.finish(code: 1, output: "")
            }
        }
        sema.wait()
        let (code, out) = box.read()
        if code == 0 { writeCString(out, to: outBuf, cap: outCap) }
        return code
    }
    #endif
    return 1
}

@_cdecl("pantheon_apple_ocr_image")
public func pantheon_apple_ocr_image(_ imagePath: UnsafePointer<CChar>?, _ outBuf: UnsafeMutablePointer<CChar>?, _ outCap: Int32) -> Int32 {
    let path = readCString(imagePath)
    guard !path.isEmpty else { return 1 }
    let url = URL(fileURLWithPath: path)
    guard let src = CGImageSourceCreateWithURL(url as CFURL, nil),
          let cgImage = CGImageSourceCreateImageAtIndex(src, 0, nil) else {
        return 1
    }

    let request = VNRecognizeTextRequest()
    request.recognitionLevel = .accurate
    request.usesLanguageCorrection = true

    let handler = VNImageRequestHandler(cgImage: cgImage, options: [:])
    do {
        try handler.perform([request])
    } catch {
        return 1
    }

    let observations = request.results ?? []
    var lines: [String] = []
    lines.reserveCapacity(observations.count)
    for obs in observations {
        if let top = obs.topCandidates(1).first {
            let trimmed = top.string.trimmingCharacters(in: .whitespacesAndNewlines)
            if !trimmed.isEmpty {
                lines.append(trimmed)
            }
        }
    }
    let joined = lines.joined(separator: "\n")
    writeCString(joined, to: outBuf, cap: outCap)
    return 0
}

@_cdecl("pantheon_apple_haptic")
public func pantheon_apple_haptic(_ pattern: Int32) -> Int32 {
    #if canImport(AppKit)
    let fb: NSHapticFeedbackManager.FeedbackPattern
    switch pattern {
    case 0:
        fb = .alignment
    case 1:
        fb = .levelChange
    case 2:
        fb = .generic
    default:
        return 0
    }
    autoreleasepool {
        NSHapticFeedbackManager.defaultPerformer.perform(fb, performanceTime: .now)
    }
    return 1
    #else
    return 0
    #endif
}
