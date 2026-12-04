import { useCallback, useEffect, useState } from "react";
import { AlertTriangle, Download, Loader2, Trash2, Upload } from "lucide-react";
import { Button } from "@/components/ui/button";
import { useToast } from "@/components/ui/toast";
import { useGlobalUpload } from "@/contexts/GlobalUploadContext";
import {
	assembleSessionBlob,
	deleteSession,
	downloadBlob,
	listRecoverableSessions,
	RECOVERY_CHANGED_EVENT,
} from "@/utils/recordingStore";
import type { RecordingSession } from "@/utils/recordingStore";

const formatApproxDuration = (chunkCount: number): string => {
	// Chunks arrive once per mediaRecorderTimeslice (1000 ms in
	// AudioRecorder), so chunk count approximates seconds of audio.
	const minutes = Math.floor(chunkCount / 60);
	const seconds = chunkCount % 60;
	return `${minutes}:${seconds.toString().padStart(2, "0")}`;
};

const downloadExtension = (mimeType: string): string => {
	if (mimeType.includes("wav")) return "wav";
	if (mimeType.includes("mp4")) return "mp4";
	if (mimeType.includes("mpeg") || mimeType.includes("mp3")) return "mp3";
	return "webm";
};

/**
 * Startup crash-recovery banner (Issue #490 / #381 follow-up).
 *
 * Mounted on the Dashboard. On mount — and whenever the recoverable set
 * changes (a recording is saved, uploaded, or discarded) — it lists
 * un-uploaded IndexedDB sessions left behind by a dismissed recorder dialog,
 * a closed tab, or a hard browser crash. The live recording, if any, is
 * excluded by listRecoverableSessions() itself.
 *
 * A session is deleted only after a confirmed successful upload, or on an
 * explicit user Discard. A failed upload leaves it listed for retry.
 */
export function RecoveryBanner() {
	const [sessions, setSessions] = useState<RecordingSession[]>([]);
	const [busyId, setBusyId] = useState<string | null>(null);
	const [busyAction, setBusyAction] = useState<"upload" | "download" | "discard" | null>(null);
	const { toast } = useToast();
	const { handleRecordingComplete } = useGlobalUpload();

	const load = useCallback(async () => {
		try {
			setSessions(await listRecoverableSessions());
		} catch (error) {
			console.warn("Failed to list recoverable recordings:", error);
		}
	}, []);

	useEffect(() => {
		void load();
		window.addEventListener(RECOVERY_CHANGED_EVENT, load);
		return () => {
			window.removeEventListener(RECOVERY_CHANGED_EVENT, load);
		};
	}, [load]);

	const handleUpload = async (session: RecordingSession) => {
		setBusyId(session.id);
		setBusyAction("upload");
		try {
			const blob = await assembleSessionBlob(session);
			await handleRecordingComplete(
				blob,
				`Recovered recording ${new Date(session.startedAt).toISOString()}`,
			);
			// Upload confirmed — only now delete the local copy.
			await deleteSession(session.id);
			setSessions((prev) => prev.filter((s) => s.id !== session.id));
			toast({
				title: "Recovered recording uploaded",
				description: "The saved recording was uploaded for transcription.",
			});
		} catch (error) {
			console.error("Failed to upload recovered recording:", error);
			toast({
				title: "Upload failed",
				description:
					"The recording is still saved on this device — try again or download it.",
			});
		} finally {
			setBusyId(null);
			setBusyAction(null);
		}
	};

	const handleDownload = async (session: RecordingSession) => {
		setBusyId(session.id);
		setBusyAction("download");
		try {
			const blob = await assembleSessionBlob(session);
			const stamp = new Date(session.startedAt)
				.toISOString()
				.slice(0, 19)
				.replace(/[:T]/g, "-");
			downloadBlob(
				blob,
				`recovered-${stamp}.${downloadExtension(session.mimeType)}`,
			);
		} catch (error) {
			console.error("Failed to download recovered recording:", error);
			toast({
				title: "Download failed",
				description: "Could not assemble the saved recording.",
			});
		} finally {
			setBusyId(null);
			setBusyAction(null);
		}
	};

	const handleDiscard = async (session: RecordingSession) => {
		const when = new Date(session.startedAt).toLocaleString();
		if (
			!window.confirm(
				`Discard the unsent recording from ${when}? This cannot be undone.`,
			)
		{
			return;
		}
		setBusyId(session.id);
		setBusyAction("discard");
		try {
			await deleteSession(session.id);
			setSessions((prev) => prev.filter((s) => s.id !== session.id));
		} catch (error) {
			console.error("Failed to discard recovered recording:", error);
			toast({
				title: "Discard failed",
				description: "Could not delete the saved recording.",
			});
		} finally {
			setBusyId(null);
			setBusyAction(null);
		}
	};

	if (sessions.length === 0) {
		return null;
	}

	return (
		<div className="mb-8 glass-card rounded-[var(--radius-card)] p-6 sm:p-8 shadow-[var(--shadow-float)] border border-amber-500/40 animate-in fade-in slide-in-from-top-4 duration-500">
			<div className="flex items-start gap-3 mb-2">
				<AlertTriangle className="h-5 w-5 text-amber-500 shrink-0 mt-0.5" />
				<div>
					<h3 className="text-lg font-bold tracking-tight text-[var(--text-primary)]">
						Unsent recording{sessions.length > 1 ? "s" : ""} found
					</h3>
					<p className="text-sm text-[var(--text-tertiary)]">
						These recordings were saved on this device when a recording ended
						without uploading — for example after closing the recorder, the
						tab, or a browser crash. Upload one to transcribe it, download it
						to keep the audio, or discard it.
					</p>
				</div>
			</div>

			<div className="space-y-3 mt-4">
				{sessions.map((session) => {
					const busy = busyId === session.id;
					return (
						<div
							key={session.id}
							className="flex flex-col sm:flex-row sm:items-center gap-3 text-sm p-3 rounded-[var(--radius-btn)] bg-[var(--bg-main)] border border-[var(--border-subtle)]"
						>
							<div className="flex-1 min-w-0">
								<div className="truncate font-medium text-[var(--text-primary)]">
									{new Date(session.startedAt).toLocaleString()}
								</div>
								<div className="text-[var(--text-tertiary)] text-xs mt-0.5">
									~{formatApproxDuration(session.chunkCount)} of audio ·{" "}
									{session.chunkCount} saved chunk{session.chunkCount === 1 ? "" : "s"}
								</div>
							</div>
							<div className="flex gap-2 shrink-0">
								<Button
									size="sm"
									onClick={() => void handleUpload(session)}
									disabled={busy}
									className="bg-brand-500 hover:bg-brand-600 text-white"
								>
									{busy && busyAction === "upload" ? (
										<Loader2 className="h-4 w-4 mr-1 animate-spin" />
									) : (
										<Upload className="h-4 w-4 mr-1" />
									)}
									Upload
								</Button>
								<Button
									size="sm"
									variant="outline"
									onClick={() => void handleDownload(session)}
									disabled={busy}
								>
									{busy && busyAction === "download" ? (
										<Loader2 className="h-4 w-4 mr-1 animate-spin" />
									) : (
										<Download className="h-4 w-4 mr-1" />
									)}
									Download
								</Button>
								<Button
									size="sm"
									variant="ghost"
									onClick={() => void handleDiscard(session)}
									disabled={busy}
									className="text-[var(--error)] hover:bg-[var(--error)]/10"
								>
									{busy && busyAction === "discard" ? (
										<Loader2 className="h-4 w-4 mr-1 animate-spin" />
									) : (
										<Trash2 className="h-4 w-4 mr-1" />
									)}
									Discard
								</Button>
							</div>
						</div>
					);
				})}
			</div>
		</div>
	);
}
