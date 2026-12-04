import { useState, useEffect, useRef } from "react";
import WaveSurfer from "wavesurfer.js";
import RecordPlugin from "wavesurfer.js/dist/plugins/record.js";
import {
	Mic,
	Square,
	Play,
	Pause,
	Upload,
	Download,
	Loader2,
	ChevronDown,
	Settings,
} from "lucide-react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useToast } from "@/components/ui/toast";
import {
	Dialog,
	DialogContent,
	DialogDescription,
	DialogHeader,
	DialogTitle,
} from "@/components/ui/dialog";
import {
	AlertDialog,
	AlertDialogAction,
	AlertDialogCancel,
	AlertDialogContent,
	AlertDialogDescription,
	AlertDialogFooter,
	AlertDialogHeader,
	AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import {
	DropdownMenu,
	DropdownMenuContent,
	DropdownMenuItem,
	DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
	createSession,
	appendChunk,
	deleteSession,
	markSessionActive,
	downloadBlob,
} from "@/utils/recordingStore";

interface AudioRecorderProps {
	isOpen: boolean;
	onClose: () => void;
	onRecordingComplete: (blob: Blob, title: string) => void;
}

// Mirror of wavesurfer.js 7.10.1 RecordPlugin's internal MIME-type choice
// (src/plugins/record.ts: findSupportedMimeType). The plugin picks the first
// supported type in this order for its MediaRecorder, and there is no public
// accessor for the chosen type, so we probe the same list to tag the
// IndexedDB session with the matching mimeType.
const SUPPORTED_MIME_TYPES = [
	"audio/webm",
	"audio/wav",
	"audio/mpeg",
	"audio/mp4",
	"audio/mp3",
];

const findSupportedMimeType = (): string => {
	if (
		typeof MediaRecorder === "undefined" ||
		typeof MediaRecorder.isTypeSupported !== "function"
	) {
		return "audio/webm";
	}
	return (
		SUPPORTED_MIME_TYPES.find((type) => MediaRecorder.isTypeSupported(type)) ??
		"audio/webm"
	);
};

const newSessionId = (): string =>
	typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
		? crypto.randomUUID()
		: `rec-${Date.now()}-${Math.random().toString(36).slice(2)}`;

const downloadExtension = (mimeType: string): string => {
	if (mimeType.includes("wav")) return "wav";
	if (mimeType.includes("mp4")) return "mp4";
	if (mimeType.includes("mpeg") || mimeType.includes("mp3")) return "mp3";
	return "webm";
};

export function AudioRecorder({
	isOpen,
	onClose,
	onRecordingComplete,
}: AudioRecorderProps) {
	const [wavesurfer, setWavesurfer] = useState<WaveSurfer | null>(null);
	const [record, setRecord] = useState<RecordPlugin | null>(null);
	const [isRecording, setIsRecording] = useState(false);
	const [isPaused, setIsPaused] = useState(false);
	const [recordingTime, setRecordingTime] = useState(0);
	const [title, setTitle] = useState("");
	const [availableDevices, setAvailableDevices] = useState<MediaDeviceInfo[]>([]);
	const [selectedDevice, setSelectedDevice] = useState("");
	const [recordedBlob, setRecordedBlob] = useState<Blob | null>(null);
	const [isUploading, setIsUploading] = useState(false);
	const [showCloseConfirm, setShowCloseConfirm] = useState(false);
	const [uploadError, setUploadError] = useState<string | null>(null);
	const [isSavedLocally, setIsSavedLocally] = useState(false);
	const { toast } = useToast();

	const micContainerRef = useRef<HTMLDivElement>(null);
	// Id of the IndexedDB session for the current take. Kept in a ref (not
	// state) because the RecordPlugin event handlers are registered once and
	// must always see the current id.
	const sessionIdRef = useRef<string | null>(null);
	// Mirror of recordedBlob for async flows (click-out autosave) that run
	// after the render that set the blob.
	const recordedBlobRef = useRef<Blob | null>(null);
	// Chain of in-flight IndexedDB chunk writes. record-end fires after the
	// final dataavailable event, but the final appendChunk may still be
	// running; awaiting this chain guarantees every chunk is durable before
	// an upload reads the session back.
	const pendingAppendsRef = useRef<Promise<void>>(Promise.resolve());
	const savedLocallyRef = useRef(false);

	const setRecordedBlobAndRef = (blob: Blob | null) => {
		recordedBlobRef.current = blob;
		setRecordedBlob(blob);
	};

	// Initialize WaveSurfer and RecordPlugin when dialog opens
	useEffect(() => {
		if (!isOpen) return;

		let activeStream: MediaStream | null = null;
		let ws: WaveSurfer | null = null;

		const init = async () => {
			try {
				activeStream = await navigator.mediaDevices.getUserMedia({ audio: true });
				const devices = await RecordPlugin.getAvailableAudioDevices();
				setAvailableDevices(devices);

				if (devices.length > 0) {
					const deviceExists = devices.some(d => d.deviceId === selectedDevice);
					if (!selectedDevice || !deviceExists) {
						setSelectedDevice(devices[0].deviceId);
					}
				}

				if (!micContainerRef.current) return;

				ws = WaveSurfer.create({
					container: micContainerRef.current,
					waveColor: "rgb(168, 85, 247)",
					progressColor: "rgb(147, 51, 234)",
					height: 80,
					normalize: true,
					interact: false,
				});

				setWavesurfer(ws);

				const recordPlugin = ws.registerPlugin(
					RecordPlugin.create({
						renderRecordedAudio: false,
						scrollingWaveform: true,
						continuousWaveform: true,
						continuousWaveformDuration: 30,
						mediaRecorderTimeslice: 1000,
					}),
				);

				// Crash protection: wavesurfer.js 7.10.1 emits
				// `record-data-available` with the raw MediaRecorder chunk on
				// every mediaRecorderTimeslice (1 s here), plus a final chunk
				// when the recorder stops. Persist each non-empty chunk to
				// IndexedDB immediately so a dismissed dialog, dead tab, or
				// hard browser crash loses at most the in-flight timeslice.
				// (appendChunk itself ignores 0-byte chunks, which the plugin
				// also emits; a storage failure must never break recording,
				// so failures are only warned about.)
				recordPlugin.on("record-data-available", (chunk: Blob) => {
					const id = sessionIdRef.current;
					if (!id) return;
					const write = appendChunk(id, chunk)
						.then(() => {
							if (!savedLocallyRef.current) {
								savedLocallyRef.current = true;
								setIsSavedLocally(true);
							}
						})
						.catch((error: unknown) => {
							console.warn("Failed to persist recording chunk:", error);
						});
					pendingAppendsRef.current = pendingAppendsRef.current
						.then(() => write)
						.catch(() => undefined);
				});

				recordPlugin.on("record-end", (blob: Blob) => {
					setRecordedBlobAndRef(blob);
					setIsRecording(false);
					setIsPaused(false);
				});

				recordPlugin.on("record-progress", (time: number) => {
					setRecordingTime(time);
				});

				setRecord(recordPlugin);

			} catch (error) {
				console.error("Failed to initialize recorder:", error);
			} finally {
				if (activeStream) {
					activeStream.getTracks().forEach(track => track.stop());
				}
			}
		};

		const timeoutId = setTimeout(init, 100);

		return () => {
			clearTimeout(timeoutId);
			if (ws) {
				ws.destroy();
			}
			if (activeStream) {
				activeStream.getTracks().forEach(track => track.stop());
			}
			// If the component unmounts mid-recording (e.g. route change),
			// the take is no longer live — let the dashboard recovery banner
			// offer it from IndexedDB.
			markSessionActive(null);
		};
	}, [isOpen]);

	useEffect(() => {
		const originalTitle = document.title;

		const handleBeforeUnload = (e: BeforeUnloadEvent) => {
			if (isRecording) {
				// NOTE: wavesurfer.js 7.10.1 keeps its MediaRecorder private,
				// so there is no public requestData() to flush the partial
				// timeslice buffer here. All completed 1 s chunks are already
				// in IndexedDB; only the in-flight chunk (< 1 s) can be lost
				// on a hard close. The warning below is the best available.
				e.preventDefault();
				e.returnValue = "Recording in progress. Are you sure you want to leave?";
				return e.returnValue;
			}
		};

		if (isRecording) {
			document.title = `🔴 Recording... - ${originalTitle}`;
			window.addEventListener("beforeunload", handleBeforeUnload);
		} else {
			document.title = originalTitle;
		}

		return () => {
			document.title = originalTitle;
			window.removeEventListener("beforeunload", handleBeforeUnload);
		};
	}, [isRecording]);

	const startRecording = async () => {
		if (!record) {
			alert("Recorder not initialized. Please close and reopen the dialog.");
			return;
		}

		try {
			const constraints: MediaTrackConstraints = {
				deviceId: selectedDevice ? { exact: selectedDevice } : undefined,
				echoCancellation: false,
				noiseSuppression: false,
				autoGainControl: true,
				channelCount: 1,
			};

			// Open the crash-safe session before the first chunk arrives.
			const id = newSessionId();
			sessionIdRef.current = id;
			markSessionActive(id);
			savedLocallyRef.current = false;
			setIsSavedLocally(false);
			setUploadError(null);
			try {
				await createSession(id, findSupportedMimeType());
			} catch (error) {
				// IndexedDB unavailable (e.g. private mode): keep recording
				// in memory only and warn, instead of failing the take.
				console.warn("Could not open autosave session:", error);
			}

			await record.startRecording(constraints);
			setIsRecording(true);
			setIsPaused(false);
			setRecordingTime(0);
			setRecordedBlobAndRef(null);
		} catch (error) {
			console.error("Failed to start recording:", error);
			alert("Failed to start recording. Please check microphone permissions and try again.");
		}
	};

	const stopRecording = () => {
		if (!record) return;
		record.stopRecording();
	};

	const togglePauseRecording = () => {
		if (!record) return;

		if (isPaused) {
			record.resumeRecording();
			setIsPaused(false);
		} else {
			record.pauseRecording();
			setIsPaused(true);
		}
	};

	const formatTime = (timeMs: number) => {
		const minutes = Math.floor(timeMs / 60000);
		const seconds = Math.floor((timeMs % 60000) / 1000);
		return `${minutes.toString().padStart(2, "0")}:${seconds.toString().padStart(2, "0")}`;
	};

	// Delete the local autosave copy. Called ONLY after an upload has
	// resolved cleanly, or never — never on failure or dismiss.
	const clearSavedSession = async () => {
		const id = sessionIdRef.current;
		if (!id) return;
		sessionIdRef.current = null;
		markSessionActive(null);
		savedLocallyRef.current = false;
		setIsSavedLocally(false);
		try {
			await deleteSession(id);
		} catch (error) {
			console.warn("Failed to clear saved recording:", error);
		}
	};

	const resetAndClose = () => {
		setRecordedBlobAndRef(null);
		setTitle("");
		setRecordingTime(0);
		setIsRecording(false);
		setIsPaused(false);
		setUploadError(null);
		onClose();
	};

	const handleUpload = async () => {
		if (!recordedBlob) return;

		setIsUploading(true);
		setUploadError(null);
		try {
			await onRecordingComplete(
				recordedBlob,
				title || `Recording ${new Date().toISOString()}`,
			);
			// Upload confirmed — only now is the local copy safe to delete.
			await clearSavedSession();
			resetAndClose();
		} catch (error) {
			console.error("Failed to upload recording:", error);
			// Issue #490: the blob AND its IndexedDB session are kept, so the
			// user can retry the upload or download the take instead of
			// silently losing it.
			setUploadError(
				error instanceof Error ? error.message : "Upload failed",
			);
		} finally {
			setIsUploading(false);
		}
	};

	const handleDownload = () => {
		if (!recordedBlob) return;
		const stamp = new Date().toISOString().slice(0, 19).replace(/[:T]/g, "-");
		downloadBlob(
			recordedBlob,
			`recording-${stamp}.${downloadExtension(recordedBlob.type)}`,
		);
	};

	// Wait until record-end has produced the final blob (or time out). The
	// final chunk is emitted via record-data-available just before the stop
	// event, so awaiting the pending IndexedDB writes first guarantees the
	// session on disk is complete even if the upload then fails.
	const waitForStoppedBlob = async (): Promise<Blob | null> => {
		const deadline = Date.now() + 5000;
		while (Date.now() < deadline) {
			if (recordedBlobRef.current) break;
			await new Promise((resolve) => setTimeout(resolve, 100));
		}
		await pendingAppendsRef.current;
		return recordedBlobRef.current;
	};

	// Click-out / Escape / "Save & Close" while recording: stop, flush the
	// final chunk to IndexedDB, then auto-upload. The IndexedDB session is
	// deleted only if the upload succeeds; on failure it stays recoverable
	// from the dashboard recovery banner.
	const stopAndAutoUpload = async () => {
		setIsUploading(true);
		try {
			stopRecording();
			const blob = await waitForStoppedBlob();
			if (!blob) {
				resetAndClose();
				return;
			}
			try {
				await onRecordingComplete(
					blob,
					title || `Recording ${new Date().toISOString()}`,
				);
				await clearSavedSession();
				toast({
					title: "Recording autosaved",
					description: "Your recording was saved and uploaded for transcription.",
				});
				resetAndClose();
			} catch (error) {
				console.error("Failed to auto-upload recording:", error);
				toast({
					title: "Upload failed — recording saved",
					description:
						"Your recording is saved on this device. Retry it from the recovery banner on the dashboard.",
				});
				resetAndClose();
			}
		} finally {
			setIsUploading(false);
		}
	};

	const handleClose = () => {
		if (isRecording) {
			stopRecording();
		}
		// Do NOT delete the IndexedDB session here: a stopped, un-uploaded
		// recording stays recoverable from the dashboard recovery banner
		// (upload / download / discard). Only clear the "live" marker so the
		// banner lists it.
		sessionIdRef.current = null;
		markSessionActive(null);
		resetAndClose();
	};

	// Intercept open changes
	const handleOpenChange = (open: boolean) => {
		if (!open) {
			if (isRecording) {
				setShowCloseConfirm(true);
			} else {
				handleClose();
			}
		}
	};

	return (
		<>
			<Dialog open={isOpen} onOpenChange={handleOpenChange}>
				<DialogContent className="sm:max-w-[600px] bg-white dark:bg-carbon-800 border-carbon-200 dark:border-carbon-700">
					<DialogHeader>
						<DialogTitle className="text-carbon-900 dark:text-carbon-100 text-xl font-bold">
							Record Audio
						</DialogTitle>
						<DialogDescription className="text-carbon-600 dark:text-carbon-400">
							Record audio directly from your microphone and upload it for
							transcription.
						</DialogDescription>
					</DialogHeader>

					<div className="space-y-6 py-4">
						{/* Title Input */}
						<div className="space-y-2">
							<label className="text-sm font-medium text-carbon-700 dark:text-carbon-300">
								Recording Title (Optional)
							</label>
							<Input
								value={title}
								onChange={(e) => setTitle(e.target.value)}
								placeholder="Enter a title for your recording..."
								className="bg-white dark:bg-carbon-800 border-carbon-300 dark:border-carbon-600 text-carbon-900 dark:text-carbon-100"
								disabled={isRecording}
							/>
						</div>

						{/* Microphone Selection */}
						{availableDevices.length > 1 && (
							<div className="space-y-2">
								<label className="text-sm font-medium text-carbon-700 dark:text-carbon-300">
									Microphone
								</label>
								<DropdownMenu>
									<DropdownMenuTrigger asChild disabled={isRecording}>
										<Button
											variant="outline"
											className="w-full justify-between bg-white dark:bg-carbon-800 border-carbon-300 dark:border-carbon-600 hover:bg-carbon-50 dark:hover:bg-carbon-700"
										>
											<div className="flex items-center gap-2">
												<Settings className="h-4 w-4" />
												<span className="truncate">
													{availableDevices.find(
														(d) => d.deviceId === selectedDevice,
													)?.label || `Microphone ${selectedDevice.slice(0, 8)}`}
												</span>
											</div>
											<ChevronDown className="h-4 w-4 opacity-50" />
										</Button>
									</DropdownMenuTrigger>
									<DropdownMenuContent className="w-full min-w-[400px] bg-white dark:bg-carbon-900 border-carbon-200 dark:border-carbon-700">
										{availableDevices.map((device) => (
											<DropdownMenuItem
												key={device.deviceId}
												onClick={() => setSelectedDevice(device.deviceId)}
												className="flex items-center gap-3 px-3 py-2 cursor-pointer hover:bg-carbon-100 dark:hover:bg-carbon-700"
											>
												<Mic className="h-4 w-4 text-carbon-500" />
												<div className="flex-1">
													<div className="text-sm font-medium text-carbon-900 dark:text-carbon-100">
														{device.label ||
															`Microphone ${device.deviceId.slice(0, 8)}`}
													</div>
													<div className="text-xs text-carbon-500 dark:text-carbon-400">
														Device ID: {device.deviceId.slice(0, 20)}...
													</div>
												</div>
												{selectedDevice === device.deviceId && (
													<div className="h-2 w-2 bg-brand-500 rounded-full"></div>
												)}
											</DropdownMenuItem>
										))}
									</DropdownMenuContent>
								</DropdownMenu>
							</div>
						)}

						{/* Recording Time */}
						<div className="text-center">
							<div className="text-3xl font-mono font-bold text-carbon-900 dark:text-carbon-100 mb-2">
								{formatTime(recordingTime)}
							</div>
							<div className="flex items-center justify-center gap-2 text-sm text-carbon-600 dark:text-carbon-400">
								{isRecording && !isPaused && (
									<div className="h-2 w-2 bg-red-500 rounded-full animate-pulse"></div>
								)}
								<span>
									{isRecording
										? isPaused
											? "Recording Paused"
											: "Recording..."
										: "Ready to Record"}
								</span>
							</div>
							{isRecording && (
								<div className="text-xs text-brand-600 dark:text-brand-400 mt-1">
									Recording continues even if you switch tabs
								</div>
							)}
							{isRecording && isSavedLocally && (
								<div className="text-xs text-green-600 dark:text-green-400 mt-1">
									Autosaving to this device — a closed tab or crash will not lose this take
								</div>
							)}
						</div>

						{/* Waveform Container */}
						<div className="relative">
							<div
								ref={micContainerRef}
								className="w-full rounded-lg p-4 bg-carbon-50 dark:bg-carbon-800/50 min-h-[120px]"
							/>
							{!isRecording && !recordedBlob && (
								<div className="absolute inset-0 flex items-center justify-center pointer-events-none">
									<div className="text-carbon-400 dark:text-carbon-500 text-sm text-center">
										<Mic className="h-8 w-8 mx-auto mb-2 opacity-50" />
										<div>Waveform will appear here during recording</div>
										{!wavesurfer && (
											<div className="text-xs text-red-400 mt-1">
												Initializing recorder...
											</div>
										)}
										{wavesurfer && !record && (
											<div className="text-xs text-yellow-400 mt-1">
												Recorder plugin loading...
											</div>
										)}
										{wavesurfer && record && (
											<div className="text-xs text-green-400 mt-1">
												Ready to record
											</div>
										)}
									</div>
								</div>
							)}
						</div>

						{/* Recording Controls */}
						<div className="flex justify-center gap-4">
							{!isRecording && !recordedBlob && (
								<Button
									onClick={startRecording}
									size="lg"
									className="bg-red-500 hover:bg-red-600 text-white px-8 py-3 rounded-xl font-medium transition-all duration-300 hover:scale-105"
								>
									<Mic className="h-5 w-5 mr-2" />
									Start Recording
								</Button>
							)}

							{isRecording && (
								<>
									<Button
										onClick={togglePauseRecording}
										size="lg"
										variant="outline"
										className="border-carbon-300 dark:border-carbon-600 hover:bg-carbon-100 dark:hover:bg-carbon-700 px-6 py-3 rounded-xl"
									>
										{isPaused ? (
											<>
												<Play className="h-5 w-5 mr-2" />
												Resume
											</>
										) : (
											<>
												<Pause className="h-5 w-5 mr-2" />
												Pause
											</>
										)}
									</Button>
									<Button
										onClick={stopRecording}
										size="lg"
										className="bg-carbon-600 hover:bg-carbon-700 text-white px-6 py-3 rounded-xl"
									>
										<Square className="h-5 w-5 mr-2" />
										Stop
									</Button>
								</>
							)}

							{recordedBlob && (
								<>
									<Button
										onClick={handleUpload}
										size="lg"
										disabled={isUploading}
										className="bg-brand-500 hover:bg-brand-600 text-white px-8 py-3 rounded-xl font-medium transition-all duration-300 hover:scale-105"
									>
										{isUploading ? (
											<>
												<Loader2 className="h-5 w-5 mr-2 animate-spin" />
												Uploading...
											</>
										) : (
											<>
												<Upload className="h-5 w-5 mr-2" />
												Upload Recording
											</>
										)}
									</Button>
									<Button
										onClick={handleDownload}
										size="lg"
										variant="outline"
										disabled={isUploading}
										className={
											uploadError
												? "border-red-500 text-red-600 dark:text-red-400 hover:bg-red-50 dark:hover:bg-red-900/20 px-6 py-3 rounded-xl"
												: "border-carbon-300 dark:border-carbon-600 hover:bg-carbon-100 dark:hover:bg-carbon-700 px-6 py-3 rounded-xl"
										}
									>
										<Download className="h-5 w-5 mr-2" />
										Download
									</Button>
								</>
							)}
						</div>

						{recordedBlob && (
							<div className="text-center text-sm text-green-600 dark:text-green-400">
								✓ Recording completed! Review and upload when ready.
							</div>
						)}

						{recordedBlob && isSavedLocally && (
							<div className="text-center text-xs text-carbon-500 dark:text-carbon-400">
								A backup of this recording is saved on this device — it will
								still be here if you close this window before uploading.
							</div>
						)}

						{uploadError && (
							<div className="text-center text-sm text-red-600 dark:text-red-400">
								Upload failed: {uploadError}. Your recording is saved on this
								device — retry the upload or download it above.
							</div>
						)}
					</div>
				</DialogContent>
			</Dialog>

			<AlertDialog open={showCloseConfirm} onOpenChange={setShowCloseConfirm}>
				<AlertDialogContent className="bg-white dark:bg-carbon-900 border-carbon-200 dark:border-carbon-700">
					<AlertDialogHeader>
						<AlertDialogTitle className="text-carbon-900 dark:text-carbon-100">Save Recording &amp; Close?</AlertDialogTitle>
						<AlertDialogDescription className="text-carbon-600 dark:text-carbon-400">
							You are currently recording audio. Closing will stop the recording
							and upload it for transcription. If the upload fails, the recording
							stays saved on this device and can be retried from the recovery
							banner on the dashboard.
						</AlertDialogDescription>
					</AlertDialogHeader>
					<AlertDialogFooter>
						<AlertDialogCancel
							onClick={() => setShowCloseConfirm(false)}
							className="bg-white dark:bg-carbon-800 text-carbon-900 dark:text-carbon-100 border-carbon-300 dark:border-carbon-600 hover:bg-carbon-100 dark:hover:bg-carbon-700"
						>
							Continue Recording
						</AlertDialogCancel>
						<AlertDialogAction
							onClick={() => {
								void stopAndAutoUpload();
							}}
							className="bg-brand-500 hover:bg-brand-600 text-white"
						>
							Save &amp; Close
						</AlertDialogAction>
					</AlertDialogFooter>
				</AlertDialogContent>
			</AlertDialog>
		</>
	);
}
