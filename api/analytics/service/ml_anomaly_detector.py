import logging
from dataclasses import asdict, is_dataclass

logger = logging.getLogger(__name__)


class MLAnomalyDetector:
    """Predict over artifacts loaded from the object store (S-15).

    The detector holds whatever ``ml.model_manager`` returned: the trained
    ``AnomalyDetectionModel`` wrapper plus its transformer, or None when no
    model could be loaded or trained — prediction then stays neutral, as
    before.
    """

    def __init__(self, monitor_id: str, artifacts: tuple[object, object] | None = None):
        self.monitor_id = monitor_id
        self.model, self.transformer = artifacts if artifacts else (None, None)
        if self.model is None:
            logger.warning(
                f"No trained model for monitor {monitor_id}; fallback to neutral prediction."
            )
    
    def predict_anomaly(self, checks: list) -> dict:
        """
        Predict if recent checks indicate an anomaly.
        
        Args:
            checks: list of check dicts from Go backend with keys:
                - responseTimeMs
                - status ("up" or "down")
                - statusCode
                - attempts
        
        Returns:
            {
                "is_anomaly": bool,
                "anomaly_score": float (0-1, where 1 = highly anomalous)
            }
        """
        # Fallback if model not loaded
        if self.model is None or self.transformer is None:
            logger.debug(f"Model not available for {self.monitor_id}, returning neutral prediction")
            return {"is_anomaly": False, "anomaly_score": 0.0}
        
        if not checks:
            logger.warning("No checks provided for anomaly detection")
            return {"is_anomaly": False, "anomaly_score": 0.0}
        
        try:
            # Transform checks to feature matrix
            feature_matrix = self.transformer.transform([
                self._check_to_feature_dict(check)
                for check in checks
            ])
            
            # Get prediction and score for the most recent check (last row)
            recent_check_features = feature_matrix[-1:]
            
            # Prediction: -1 = anomaly, 1 = normal
            prediction = self.model.predict(recent_check_features)[0]
            
            # Anomaly score: lower = more anomalous
            # IsolationForest uses score_samples(), not predict_proba()
            score = self.model.score_samples(recent_check_features)[0]
            
            # Convert to 0-1 scale where 1 = highly anomalous
            # Isolation Forest scores range roughly from -0.3 to 0.0
            # We normalize: 0.0 -> 0.0 (normal), -0.3 -> 1.0 (anomalous)
            anomaly_score = max(0.0, min(1.0, -score / 0.3))
            
            is_anomaly = bool(prediction == -1)
            
            logger.debug(
                f"Monitor {self.monitor_id}: "
                f"prediction={prediction}, raw_score={score:.3f}, normalized_score={anomaly_score:.3f}"
            )
            
            return {
                "is_anomaly": is_anomaly,
                "anomaly_score": float(anomaly_score)
            }
        
        except Exception as e:
            logger.error(f"Prediction failed for {self.monitor_id}: {e}")
            return {"is_anomaly": False, "anomaly_score": 0.0}

    def _check_to_feature_dict(self, check) -> dict:
        if isinstance(check, dict):
            return check

        if is_dataclass(check):
            check = asdict(check)

        return {
            "responseTimeMs": getattr(check, "response_time_ms", 0) if not isinstance(check, dict) else check.get("response_time_ms", 0),
            "status": "up" if (getattr(check, "success", False) if not isinstance(check, dict) else check.get("success", False)) else "down",
            "statusCode": getattr(check, "status_code", 0) if not isinstance(check, dict) else check.get("status_code", 0),
            "attempts": getattr(check, "attempts", 1) if not isinstance(check, dict) else check.get("attempts", 1),
        }
